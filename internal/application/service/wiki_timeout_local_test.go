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
	t.Setenv("WEKNORA_WIKI_INGEST_TIMEOUT", "")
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
	require.Equal(t, 390*time.Minute, wikiClaimLifetime())
	require.Equal(t, 7*time.Hour, wikiProtectionLifetime())
}

func TestWikiCustomProtectionLifetime(t *testing.T) {
	for _, tc := range []struct {
		value                      string
		timeout, claim, protection time.Duration
	}{
		{"12h", 12 * time.Hour, 750 * time.Minute, 13 * time.Hour},
		{"24h", 24 * time.Hour, 1470 * time.Minute, 25 * time.Hour},
		{"2h", 2 * time.Hour, 150 * time.Minute, 7 * time.Hour},
		{"invalid", 6 * time.Hour, 390 * time.Minute, 7 * time.Hour},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("WEKNORA_WIKI_INGEST_TIMEOUT", tc.value)
			require.Equal(t, tc.timeout, WikiIngestTimeout())
			require.Equal(t, tc.claim, wikiClaimLifetime())
			require.Equal(t, tc.protection, wikiProtectionLifetime())
		})
	}
}
