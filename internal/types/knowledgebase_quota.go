package types

// Personal quotas are global, independent of workspace membership and role.
const (
	KBQuotaEnabledKey = "tenant.kb_quota_enabled"
	KBQuotaLimitKey   = "tenant.max_kbs_per_user"
	DefaultKBQuota    = int64(5)
)
