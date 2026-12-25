package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func quotaFixture(t *testing.T) (*knowledgeBaseService, *systemSettingService, *gorm.DB) {
	t.Helper()
	// The existing fixture uses a private SQLite file or an isolated PostgreSQL schema.
	db := progressTestDB(t)
	pool, err := db.DB()
	require.NoError(t, err)
	if db.Dialector.Name() == "sqlite" {
		pool.SetMaxOpenConns(1)
	}
	require.NoError(t, db.AutoMigrate(&types.SystemSetting{}))
	require.NoError(t, db.Exec("CREATE TABLE users (id TEXT PRIMARY KEY, is_system_admin BOOLEAN, deleted_at TIMESTAMP)").Error)
	require.NoError(t, db.Exec("INSERT INTO users VALUES ('owner',false,NULL),('other',false,NULL),('root',true,NULL)").Error)
	require.NoError(t, db.Create(&[]types.Tenant{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}).Error)
	settings := &systemSettingService{
		repo: repository.NewSystemSettingRepository(db), cache: make(map[string]*types.SystemSetting),
	}
	settings.loaded.Store(true)
	return &knowledgeBaseService{repo: repository.NewKnowledgeBaseRepositoryWithQuota(db, settings)}, settings, db
}

func quotaContext(user string, tenant uint64, role types.TenantRole) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenant)
	ctx = context.WithValue(ctx, types.UserIDContextKey, user)
	return context.WithValue(ctx, types.TenantRoleContextKey, role)
}

func requireKBQuota(t *testing.T, err error, used, limit int64) {
	t.Helper()
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, repository.ErrKBQuotaExceeded, appErr.Code)
	require.Equal(t, http.StatusConflict, appErr.HTTPCode)
	require.Equal(t, map[string]int64{"used": used, "limit": limit}, appErr.Details)
}

func TestKBQuotaAcrossWorkspaces(t *testing.T) {
	s, _, db := quotaFixture(t)
	a := quotaContext("owner", 1, types.TenantRoleOwner)
	b := quotaContext("owner", 2, types.TenantRoleAdmin)
	var first string
	for i, ctx := range []context.Context{a, b, a, b, a} {
		kb, err := s.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "kb", CreatorID: "root"})
		require.NoError(t, err)
		require.Equal(t, "owner", kb.CreatorID)
		if i == 0 {
			first = kb.ID
		}
	}
	_, err := s.CreateKnowledgeBase(b, &types.KnowledgeBase{Name: "sixth", Type: types.KnowledgeBaseTypeFAQ})
	requireKBQuota(t, err, 5, 5)
	_, err = s.DuplicateKnowledgeBase(a, first)
	requireKBQuota(t, err, 5, 5)
	_, err = s.CreateKnowledgeBase(a, &types.KnowledgeBase{Name: "internal", IsTemporary: true})
	require.NoError(t, err)
	_, err = s.CreateKnowledgeBase(quotaContext("other", 1, types.TenantRoleContributor), &types.KnowledgeBase{Name: "other"})
	require.NoError(t, err)
	require.NoError(t, s.repo.DeleteKnowledgeBase(a, first))
	_, err = s.CreateKnowledgeBase(b, &types.KnowledgeBase{Name: "replacement"})
	require.NoError(t, err)
	_, err = s.CreateKnowledgeBase(a, &types.KnowledgeBase{Name: "full"})
	requireKBQuota(t, err, 5, 5)
	require.NoError(t, db.Exec("UPDATE tenants SET deleted_at=CURRENT_TIMESTAMP WHERE id=2").Error)
	_, err = s.CreateKnowledgeBase(a, &types.KnowledgeBase{Name: "active"})
	require.NoError(t, err)
}

func TestKBQuotaSettings(t *testing.T) {
	s, settings, _ := quotaFixture(t)
	ctx := quotaContext("owner", 1, types.TenantRoleOwner)
	admin := quotaContext("root", 1, types.TenantRoleContributor)
	rows, err := settings.List(admin)
	require.NoError(t, err)
	values := map[string]string{}
	for _, row := range rows {
		values[row.Key] = string(row.Value)
	}
	require.Equal(t, "true", values[types.KBQuotaEnabledKey])
	require.Equal(t, "5", values[types.KBQuotaLimitKey])
	for _, bad := range []any{0, -1, 1.5, true, nil} {
		_, err = settings.Update(admin, types.KBQuotaLimitKey, bad)
		require.Error(t, err)
	}
	_, err = settings.Update(admin, types.KBQuotaEnabledKey, "false")
	require.Error(t, err)
	set := func(key string, v any) {
		t.Helper()
		_, err := settings.Update(admin, key, v)
		require.NoError(t, err)
	}
	create := func(ctx context.Context) error {
		_, err := s.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "settings"})
		return err
	}
	set(types.KBQuotaLimitKey, float64(1))
	require.NoError(t, create(ctx))
	requireKBQuota(t, create(ctx), 1, 1)
	set(types.KBQuotaEnabledKey, false)
	require.NoError(t, create(ctx))
	set(types.KBQuotaEnabledKey, true)
	requireKBQuota(t, create(ctx), 2, 1)
	set(types.KBQuotaLimitKey, 3)
	require.NoError(t, create(ctx))
	requireKBQuota(t, create(ctx), 3, 3)
	require.NoError(t, settings.Reset(admin, types.KBQuotaLimitKey))
	require.NoError(t, create(ctx))
	for range 7 {
		require.NoError(t, create(admin))
		require.NoError(t, create(quotaContext("system-1", 1, types.TenantRoleAdmin)))
	}
	require.NoError(t, create(ctx))
	requireKBQuota(t, create(ctx), 5, 5)
}

func TestKBQuotaCloneAndRetry(t *testing.T) {
	s, settings, db := quotaFixture(t)
	ctx := quotaContext("owner", 1, types.TenantRoleOwner)
	_, err := settings.Update(ctx, types.KBQuotaLimitKey, 2)
	require.NoError(t, err)
	source, err := s.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "source"})
	require.NoError(t, err)
	target := &types.KnowledgeBase{ID: "reserved", TenantID: 1, CreatorID: "owner"}
	taskCtx, err := access.WithKBTransferTask(t.Context(), source, target, 1, access.KBTransferClone, "task", true)
	require.NoError(t, err)
	for range 2 {
		_, dst, err := s.CopyKnowledgeBase(taskCtx, source.ID, target.ID)
		require.NoError(t, err)
		require.Equal(t, "owner", dst.CreatorID)
	}
	worker := &knowledgeService{kbService: s, tenantRepo: repository.NewTenantRepository(db)}
	payload, err := json.Marshal(types.KBClonePayload{
		SourceID: source.ID, TargetID: "new", CreatorID: "owner", CreateTarget: true, TaskID: "over", TenantID: 1,
		Initiator: types.TaskInitiatorFromContext(ctx), Language: "zh-CN",
	})
	require.NoError(t, err)
	err = worker.ProcessKBClone(t.Context(), asynq.NewTask("kb_clone", payload))
	require.ErrorIs(t, err, asynq.SkipRetry)
	progress, err := worker.GetKBCloneProgress(t.Context(), "over")
	require.NoError(t, err)
	require.Equal(t, types.KBCloneStatusFailed, progress.Status)
	require.Contains(t, progress.Message, "2/2")
	_, err = s.repo.GetKnowledgeBaseByID(ctx, "new")
	require.ErrorIs(t, err, repository.ErrKnowledgeBaseNotFound)
}

func TestKBQuotaConcurrentCreation(t *testing.T) {
	s, _, db := quotaFixture(t)
	owner := quotaContext("owner", 1, types.TenantRoleOwner)
	for range 4 {
		_, err := s.CreateKnowledgeBase(owner, &types.KnowledgeBase{Name: "seed"})
		require.NoError(t, err)
	}
	const attempts = 16
	start := make(chan struct{})
	results := make(chan error, attempts)
	for i := range attempts {
		go func() {
			ctx := quotaContext("owner", uint64(1+i%2), types.TenantRoleContributor)
			<-start
			_, err := s.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "concurrent"})
			results <- err
		}()
	}
	close(start)
	var accepted int
	for range attempts {
		err := <-results
		if err == nil {
			accepted++
			continue
		}
		requireKBQuota(t, err, 5, 5)
	}
	require.Equal(t, 1, accepted)
	var count int64
	require.NoError(t, db.Model(&types.KnowledgeBase{}).Count(&count).Error)
	require.Equal(t, int64(5), count)
}
