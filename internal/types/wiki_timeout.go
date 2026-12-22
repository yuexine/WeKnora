package types

import "time"

// WikiIngestTimeout is the default for a single ingest attempt, including follow-up
// and recovery triggers. Keep finalization and unrelated tasks independent.
const WikiIngestTimeout = 6 * time.Hour
