package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

// Never delete by knowledge ID. The same document can already have a newer
// index by the time a slow writer returns an error or finishes its cleanup.
func removeParseIndexes(
	ctx context.Context,
	engine *retriever.CompositeRetrieveEngine,
	ids []string,
	dim int,
	kind string,
) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for batch := range slices.Chunk(ids, 100) {
		if err := engine.DeleteByChunkIDList(ctx, batch, dim, kind); err != nil {
			logger.Warnf(ctx, "Delete %d retired chunk indexes: %v", len(batch), err)
		}
	}
}

func (s *knowledgeService) retireParseImages(
	ctx context.Context, kb *types.KnowledgeBase, id string, urls []string,
) {
	if len(urls) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resolver := s.newPathFileServiceResolver(ctx, kb, s.resolveFileService(ctx, kb))
	remove := func() {
		deleteExtractedImagesWithResolver(ctx, resolver, knowledgeResourceOwners(s.resourceCatalog, id), urls)
	}
	if store, ok := s.repo.(repository.KnowledgeIndexStore); ok {
		if err := store.RetireImages(ctx, id, attemptFromCtx(ctx), remove); err != nil {
			logger.Warnf(ctx, "Retire images for %s: %v", id, err)
		}
		return
	}
	remove()
}

func (s *knowledgeService) retireParseGraph(ctx context.Context, k *types.Knowledge) {
	if s.graphEngine == nil || s.currentAttemptSuperseded(ctx, k.ID) || s.isKnowledgeSourceReplaced(ctx, k) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	remove := func() error {
		ns := types.NameSpace{KnowledgeBase: k.KnowledgeBaseID, Knowledge: k.ID}
		return s.graphEngine.DelGraph(ctx, []types.NameSpace{ns})
	}
	var err error
	if store, ok := s.repo.(repository.KnowledgeIndexStore); ok {
		err = store.WithAttemptMutation(ctx, k.ID, attemptFromCtx(ctx), remove)
	} else {
		err = remove()
	}
	if err != nil {
		logger.Warnf(ctx, "Delete retired graph for %s: %v", k.ID, err)
	}
}

func (s *knowledgeService) startProcessing(
	ctx context.Context,
	k *types.Knowledge,
	attempt int,
	trace string,
) (context.Context, bool, error) {
	// Pre-upgrade tasks carry no attempt. New tasks always reuse the number
	// assigned before enqueue, including retries on a different worker.
	if attempt <= 0 {
		if store, ok := s.repo.(repository.KnowledgeIndexStore); ok {
			n, err := store.AdoptLegacyParse(ctx, k, newParseRoot(k.ID, trace))
			if err != nil || n == 0 {
				return ctx, false, err
			}
			attempt = n
		} else {
			_, n, err := s.tracker().OpenAttempt(ctx, k.ID, trace)
			if err != nil {
				return ctx, false, err
			}
			attempt = n
		}
	}
	ctx = withAttempt(ctx, attempt)
	markKnowledgeProcessing(k, time.Now())
	if store, ok := s.repo.(repository.KnowledgeIndexStore); ok {
		saved, err := store.SaveParseProgress(ctx, k, attempt)
		return ctx, saved, err
	}
	return ctx, true, s.updateKnowledgeUnlessSourceReplaced(ctx, k)
}

func (s *knowledgeService) failIndexBuild(ctx context.Context, k *types.Knowledge, cause error) error {
	k.ParseStatus = types.ParseStatusFailed
	k.ErrorMessage = cause.Error()
	k.UpdatedAt = time.Now()
	return s.updateKnowledgeUnlessSourceReplaced(ctx, k)
}

func (s *knowledgeService) publishIndex(ctx context.Context, k *types.Knowledge, chunks []*types.Chunk,
	previousSize int64, pending *types.TaskPendingOp, images []*types.TaskPendingOp, downloadedPath string,
) (repository.IndexPublication, error) {
	if store, ok := s.repo.(repository.KnowledgeIndexStore); ok {
		return store.PublishKnowledgeIndex(ctx, k, attemptFromCtx(ctx), chunks, pending, images, downloadedPath)
	}
	// Non-SQL implementations have no transactional task store.
	var result repository.IndexPublication
	if err := s.chunkRepo.CreateChunks(ctx, chunks); err != nil {
		return result, err
	}
	if err := s.repo.UpdateKnowledge(ctx, k); err != nil {
		return result, err
	}
	result.Applied = true
	result.StorageDelta = k.StorageSize - previousSize
	if result.StorageDelta != 0 {
		return result, s.tenantRepo.AdjustStorageUsed(ctx, k.TenantID, result.StorageDelta)
	}
	return result, nil
}

func postProcessPayload(ctx context.Context, k *types.Knowledge) ([]byte, error) {
	payload := types.KnowledgePostProcessPayload{
		TenantID: k.TenantID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID,
		Language: types.LanguageFromContextOrDefault(ctx), Attempt: attemptFromCtx(ctx),
	}
	langfuse.InjectTracing(ctx, &payload)
	return json.Marshal(payload)
}

func postProcessID(id, generation int64) string {
	return fmt.Sprintf("knowledge:post:%d:%d", id, generation)
}

func imageID(id, generation int64) string {
	return fmt.Sprintf("knowledge:image:%d:%d", id, generation)
}

func dispatchPostProcess(queue interfaces.TaskEnqueuer, op *types.TaskPendingOp) error {
	return enqueuePostProcess(queue, op, postProcessID(op.ID, op.ClaimEpoch))
}

func enqueuePostProcess(queue interfaces.TaskEnqueuer, op *types.TaskPendingOp, id string) error {
	opts := append(knowledgePostProcessTaskOptions(), asynq.TaskID(id))
	_, err := queue.Enqueue(asynq.NewTask(types.TypeKnowledgePostProcess, op.Payload, opts...))
	if errors.Is(err, asynq.ErrTaskIDConflict) || errors.Is(err, asynq.ErrDuplicateTask) {
		return nil
	}
	return err
}

func dispatchImage(queue interfaces.TaskEnqueuer, op *types.TaskPendingOp) error {
	return enqueueImage(queue, op, imageID(op.ID, op.ClaimEpoch))
}

func enqueueImage(queue interfaces.TaskEnqueuer, op *types.TaskPendingOp, id string) error {
	var p types.ImageMultimodalPayload
	if err := json.Unmarshal(op.Payload, &p); err != nil {
		return err
	}
	p.PendingOpID = op.ID
	p.ClaimEpoch = op.ClaimEpoch
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = queue.Enqueue(asynq.NewTask(
		types.TypeImageMultimodal,
		data,
		asynq.Queue(types.QueueMultimodal),
		asynq.TaskID(id),
		asynq.MaxRetry(maxImageRetries),
		asynq.Timeout(30*time.Minute),
	))
	if errors.Is(err, asynq.ErrTaskIDConflict) || errors.Is(err, asynq.ErrDuplicateTask) {
		return nil
	}
	return err
}

// replayDeliveryID returns an empty ID when no delivery is needed. A database
// lease expiring does not imply that the broker has lost the original task.
func (h *HousekeepingService) replayDeliveryID(ctx context.Context, op types.TaskPendingOp) (string, error) {
	if op.Op == "await_images" {
		return "", nil
	}
	queue, taskID := types.QueuePostProcess, postProcessID
	if op.TaskType == types.TypeImageMultimodal {
		queue, taskID = types.QueueMultimodal, imageID
	}
	// Reuse the initial ID so a delayed producer races on the same broker key.
	replacement := taskID(op.ID, 0)
	inspector, ok := h.inspector.(interfaces.RuntimeTaskInspector)
	if !ok {
		if _, redisBacked := h.task.(*asynq.Client); redisBacked {
			return "", errors.New("cannot inspect durable handoff queue")
		}
		// Lite reserves the task ID across execution and retries and has no archive.
		return replacement, nil
	}
	// Older releases used a new suffix per sweep. StartImage and ReleaseImage
	// also advance the epoch while Asynq retries keep the same delivery ID.
	// Probe exact IDs, starting with the common :0, never scan the queue.
	for generation := int64(0); generation <= op.ClaimEpoch; generation++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		task, supported, err := inspector.GetRuntimeTask(ctx, queue, taskID(op.ID, generation))
		switch {
		case errors.Is(err, asynq.ErrQueueNotFound):
			return replacement, nil
		case errors.Is(err, asynq.ErrTaskNotFound):
			continue
		case err != nil:
			return "", err
		case !supported || task == nil:
			return "", errors.New("handoff task state unavailable")
		}
		switch task.State {
		case types.RuntimeTaskPending, types.RuntimeTaskActive, types.RuntimeTaskRetry, types.RuntimeTaskScheduled:
			return "", nil
		case types.RuntimeTaskArchived, types.RuntimeTaskCompleted:
			// Redis retains terminal IDs. Only bypass a reserved base ID.
			if generation == 0 {
				replacement = taskID(op.ID, op.ClaimEpoch+1)
			}
		default:
			return "", fmt.Errorf("unknown handoff task state %q", task.State)
		}
	}
	return replacement, nil
}

// rearmPostProcess leases only a bounded batch. A crash after claiming a row
// delays the next attempt by one lease. The consumer fences the DB transition.
func (h *HousekeepingService) rearmPostProcess(ctx context.Context) {
	if h.task == nil {
		return
	}
	const lease = 5 * time.Minute
	now := time.Now().UTC()
	db := h.db.WithContext(ctx)
	var ops []types.TaskPendingOp
	eligible := db.Model(&types.TaskPendingOp{}).
		Where("scope = ?", types.TaskScopeKnowledge).
		Where("(task_type = ? AND op IN ?) OR (task_type = ? AND op = ?)",
			types.TypeKnowledgePostProcess, []string{"publish", "await_images"},
			types.TypeImageMultimodal, "image").
		Where("claimed_at IS NULL OR claimed_at < ?", now.Add(-lease))
	if err := eligible.Order("COALESCE(claimed_at, enqueued_at), id").Limit(100).Find(&ops).Error; err != nil {
		logger.Warnf(ctx, "Load post-process handoffs: %v", err)
		return
	}
	for _, op := range ops {
		if err := h.replayPostProcess(ctx, op, now, lease); err != nil {
			logger.Warnf(ctx, "Replay post-process handoff %d: %v", op.ID, err)
		}
	}
}

func (h *HousekeepingService) replayPostProcess(
	ctx context.Context,
	op types.TaskPendingOp,
	now time.Time,
	lease time.Duration,
) error {
	db := h.db.WithContext(ctx)
	deliveryID, inspectErr := h.replayDeliveryID(ctx, op)
	// Rotate live and uninspectable rows out of the first 100 without
	// invalidating a waiting delivery or extending the worker start deadline.
	updates := map[string]any{"claimed_at": now}
	if deliveryID != "" {
		updates["claim_epoch"] = op.ClaimEpoch + 1
	}
	claim := db.Model(&types.TaskPendingOp{}).
		Where("id = ? AND claim_epoch = ? AND op = ?", op.ID, op.ClaimEpoch, op.Op).
		Where("claimed_at IS NULL OR claimed_at < ?", now.Add(-lease)).
		UpdateColumns(updates)
	if claim.Error != nil || claim.RowsAffected == 0 {
		return claim.Error
	}
	if deliveryID != "" {
		op.ClaimEpoch++
	}
	var p types.KnowledgePostProcessPayload
	if err := json.Unmarshal(op.Payload, &p); err != nil {
		return err
	}
	var live int64
	// A KB is soft-deleted before its documents are cleaned up. A surviving
	// processing row must not rearm image or publish work for that KB.
	liveKB := db.Model(&types.KnowledgeBase{}).Select("1").
		Where("id = ? AND tenant_id = ?", p.KnowledgeBaseID, op.TenantID)
	err := db.Model(&types.Knowledge{}).
		Where("EXISTS (?)", liveKB).
		Where("id = ? AND tenant_id = ? AND knowledge_base_id = ? AND parse_status = ?",
			op.ScopeID, op.TenantID, p.KnowledgeBaseID, types.ParseStatusProcessing).
		Where("COALESCE((SELECT MAX(attempt) FROM knowledge_processing_spans WHERE knowledge_id = ?),0) = ?",
			op.ScopeID, p.Attempt).
		Count(&live).
		Error
	if err != nil {
		return err
	}
	if live == 0 || p.KnowledgeID != op.ScopeID || p.TenantID != op.TenantID {
		return db.Where("claim_epoch = ? AND op = ?", op.ClaimEpoch, op.Op).Delete(&op).Error
	}
	if deliveryID == "" {
		return inspectErr
	}
	if op.TaskType == types.TypeImageMultimodal {
		return enqueueImage(h.task, &op, deliveryID)
	}
	return enqueuePostProcess(h.task, &op, deliveryID)
}
