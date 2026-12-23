package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

type handoffInspector struct {
	interfaces.TaskInspector
	interfaces.RuntimeTaskInspector
	broker *asynq.Inspector
	lookup func(string, string) (*types.RuntimeTaskInfo, bool, error)
}

func (i handoffInspector) GetRuntimeTask(_ context.Context, queue, id string) (*types.RuntimeTaskInfo, bool, error) {
	if i.lookup != nil {
		return i.lookup(queue, id)
	}
	task, err := i.broker.GetTaskInfo(queue, id)
	if err != nil {
		return nil, true, err
	}
	return &types.RuntimeTaskInfo{ID: task.ID, State: types.RuntimeTaskState(task.State.String())}, true, nil
}

func handoffFixture(t *testing.T) (*HousekeepingService, *asynq.Inspector, types.TaskPendingOp) {
	t.Helper()
	f, _, _ := imagePublicationFixture(t)
	opt := asynq.RedisClientOpt{Addr: miniredis.RunT(t).Addr()}
	client := asynq.NewClient(opt)
	inspector := asynq.NewInspector(opt)
	t.Cleanup(func() { _ = client.Close(); _ = inspector.Close() })
	var op types.TaskPendingOp
	require.NoError(t, f.db.Where("op = ?", "image").Take(&op).Error)
	return &HousekeepingService{db: f.db, task: client, inspector: handoffInspector{broker: inspector}}, inspector, op
}

func expireHandoff(t *testing.T, h *HousekeepingService, id int64) {
	t.Helper()
	require.NoError(t, h.db.Model(&types.TaskPendingOp{}).Where("id = ?", id).
		UpdateColumn("claimed_at", time.Now().UTC().Add(-6*time.Minute)).Error)
	h.rearmPostProcess(context.Background())
}

func TestHandoffReplayBacklog(t *testing.T) {
	h, broker, op := handoffFixture(t)
	require.NoError(t, dispatchImage(h.task, &op))
	for range 12 {
		expireHandoff(t, h, op.ID)
	}
	pending, err := broker.ListPendingTasks(types.QueueMultimodal, asynq.PageSize(100))
	require.NoError(t, err)
	var current types.TaskPendingOp
	require.NoError(t, h.db.First(&current, op.ID).Error)
	t.Logf("one image, 12 expired leases: pending=%d epoch=%d", len(pending), current.ClaimEpoch)
	require.Equal(t, 1, len(pending))
	require.Equal(t, op.ClaimEpoch, current.ClaimEpoch)
	require.NotNil(t, current.ClaimedAt)
	require.WithinDuration(t, time.Now(), *current.ClaimedAt, time.Minute)
}

func TestHandoffReplayLostAndArchived(t *testing.T) {
	h, broker, op := handoffFixture(t)
	// Redis has no queue yet. Simulate two sweepers with the same stale row.
	require.NoError(t, h.db.Model(&op).UpdateColumn("claimed_at", nil).Error)
	now := time.Now().UTC()
	for range 2 {
		require.NoError(t, h.replayPostProcess(context.Background(), op, now, 5*time.Minute))
	}
	single := func() *asynq.TaskInfo {
		t.Helper()
		tasks, err := broker.ListPendingTasks(types.QueueMultimodal)
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		return tasks[0]
	}
	first := single()
	var p types.ImageMultimodalPayload
	require.NoError(t, json.Unmarshal(first.Payload, &p))
	require.Equal(t, op.ID, p.PendingOpID)
	require.Greater(t, p.ClaimEpoch, op.ClaimEpoch)

	// An initial producer resuming after the recovery must collide with it.
	require.NoError(t, dispatchImage(h.task, &op))
	single()
	require.NoError(t, broker.DeleteTask(types.QueueMultimodal, first.ID))
	expireHandoff(t, h, op.ID)
	replacement := single()
	require.NoError(t, broker.ArchiveTask(types.QueueMultimodal, replacement.ID))
	expireHandoff(t, h, op.ID)
	require.NotEqual(t, replacement.ID, single().ID)
	expireHandoff(t, h, op.ID)
	single()
}

func TestHandoffReplayOlderGeneration(t *testing.T) {
	for _, state := range []types.RuntimeTaskState{
		types.RuntimeTaskPending, types.RuntimeTaskActive, types.RuntimeTaskScheduled, types.RuntimeTaskRetry,
	} {
		t.Run(string(state), func(t *testing.T) {
			h, _, op := handoffFixture(t)
			// StartImage and ReleaseImage change the DB epoch, but the broker
			// keeps the original delivery ID on retry.
			op.ClaimEpoch = 5
			require.NoError(t, h.db.Model(&op).UpdateColumns(map[string]any{
				"claimed_at": nil, "claim_epoch": op.ClaimEpoch,
			}).Error)
			older := fmt.Sprintf("knowledge:image:%d:3", op.ID)
			h.inspector = handoffInspector{lookup: func(q, id string) (*types.RuntimeTaskInfo, bool, error) {
				require.Equal(t, types.QueueMultimodal, q)
				if id == older {
					return &types.RuntimeTaskInfo{State: state}, true, nil
				}
				return nil, true, asynq.ErrTaskNotFound
			}}
			h.rearmPostProcess(context.Background())
			var after types.TaskPendingOp
			require.NoError(t, h.db.First(&after, op.ID).Error)
			require.Equal(t, op.ClaimEpoch, after.ClaimEpoch)
			require.NotNil(t, after.ClaimedAt)
		})
	}
}

func TestHandoffReplayRedisError(t *testing.T) {
	h, broker, op := handoffFixture(t)
	require.NoError(t, dispatchImage(h.task, &op))
	h.inspector = handoffInspector{lookup: func(q, id string) (*types.RuntimeTaskInfo, bool, error) {
		return nil, true, errors.New("timeout")
	}}
	require.NoError(t, h.db.Model(&op).UpdateColumn("claimed_at", nil).Error)
	err := h.replayPostProcess(context.Background(), op, time.Now().UTC(), 5*time.Minute)
	require.ErrorContains(t, err, "timeout")
	var after types.TaskPendingOp
	require.NoError(t, h.db.First(&after, op.ID).Error)
	require.Equal(t, op.ClaimEpoch, after.ClaimEpoch)
	require.NotNil(t, after.ClaimedAt)
	pending, err := broker.ListPendingTasks(types.QueueMultimodal)
	require.NoError(t, err)
	require.Len(t, pending, 1)
}

func TestHandoffReplayRotatesLiveBatch(t *testing.T) {
	h, broker, first := handoffFixture(t)
	expired := time.Now().UTC().Add(-6 * time.Minute)
	require.NoError(t, h.db.Model(&first).UpdateColumn("claimed_at", expired).Error)
	require.NoError(t, dispatchImage(h.task, &first))
	var missing int64
	for n := 1; n <= 100; n++ {
		op := first
		op.ID = 0
		op.ClaimedAt = &expired
		require.NoError(t, h.db.Create(&op).Error)
		if n == 100 {
			missing = op.ID
			break
		}
		require.NoError(t, dispatchImage(h.task, &op))
	}
	// The 101st operation belongs to the same document as the busy first 100.
	// A document-level check or skipping the lease refresh would starve it.
	for _, want := range []int{100, 101} {
		h.rearmPostProcess(context.Background())
		tasks, err := broker.ListPendingTasks(types.QueueMultimodal, asynq.PageSize(200))
		require.NoError(t, err)
		require.Len(t, tasks, want)
	}
	_, err := broker.GetTaskInfo(types.QueueMultimodal, fmt.Sprintf("knowledge:image:%d:0", missing))
	require.NoError(t, err)
}

func TestHandoffReplayPublish(t *testing.T) {
	h, broker, _ := handoffFixture(t)
	var post types.TaskPendingOp
	require.NoError(t, h.db.Where("op = ?", "await_images").Take(&post).Error)
	expireHandoff(t, h, post.ID)
	require.NoError(t, h.db.First(&post, post.ID).Error)
	require.Zero(t, post.ClaimEpoch)
	// An older release may have advanced the epoch while waiting for images.
	post.Op, post.ClaimEpoch = "publish", 3
	require.NoError(t, h.db.Save(&post).Error)
	require.NoError(t, dispatchPostProcess(h.task, &post))
	expireHandoff(t, h, post.ID)
	pending, err := broker.ListPendingTasks(types.QueuePostProcess)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.NoError(t, broker.DeleteTask(types.QueuePostProcess, pending[0].ID))
	expireHandoff(t, h, post.ID)
	pending, err = broker.ListPendingTasks(types.QueuePostProcess)
	require.NoError(t, err)
	require.Len(t, pending, 1)
}
