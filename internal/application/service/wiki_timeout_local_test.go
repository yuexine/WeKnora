package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func TestWikiSixHourEnvelope(t *testing.T) {
	r := miniredis.RunT(t)
	opt := asynq.RedisClientOpt{Addr: r.Addr()}
	client := asynq.NewClient(opt)
	defer client.Close()
	inspector := asynq.NewInspector(opt)
	defer inspector.Close()
	require.NoError(t, enqueueWikiIngestTrigger(context.Background(), client, 1, "synthetic"))
	jobs, err := inspector.ListScheduledTasks(types.QueueWiki)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, types.TypeWikiIngest, jobs[0].Type)
	require.Equal(t, 6*time.Hour, jobs[0].Timeout)
	require.Equal(t, 390*time.Minute, wikiClaimStaleAfter)
	require.Equal(t, 7*time.Hour, wikiDeletedTTL)
	require.Equal(t, 7*time.Hour, wikiIdentityClaimTTL)
	t.Logf("queue=%s task=%s timeout=%v reclaim=%v deleted=%v identity=%v", types.QueueWiki, jobs[0].Type, jobs[0].Timeout, wikiClaimStaleAfter, wikiDeletedTTL, wikiIdentityClaimTTL)
}
