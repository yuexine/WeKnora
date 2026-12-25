package repository

import (
	"context"
	"fmt"
	"net/http"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// Wrap the upstream writer once for normal creation, settings-only duplication
// and clone workers. All other methods (including updates) pass through.
type quotaKBRepository struct {
	interfaces.KnowledgeBaseRepository
	db       *gorm.DB
	settings interfaces.SystemSettingService
}

// NewKnowledgeBaseRepositoryWithQuota is the application provider for the
// shared knowledge base repository. The embedded writer remains transaction-aware.
func NewKnowledgeBaseRepositoryWithQuota(
	db *gorm.DB, settings interfaces.SystemSettingService,
) interfaces.KnowledgeBaseRepository {
	return &quotaKBRepository{
		KnowledgeBaseRepository: NewKnowledgeBaseRepository(db),
		db:                      db,
		settings:                settings,
	}
}

func (r *quotaKBRepository) CreateKnowledgeBase(ctx context.Context, kb *types.KnowledgeBase) error {
	// The service records the authenticated user, or the original creator from
	// the reserved clone destination. Machine credentials have no personal owner.
	if kb.IsTemporary || kb.CreatorID == "" || types.IsSyntheticUserID(kb.CreatorID) ||
		!r.settings.GetBool(ctx, types.KBQuotaEnabledKey, "", true) {
		return r.KnowledgeBaseRepository.CreateKnowledgeBase(ctx, kb)
	}
	limit := r.settings.GetInt(ctx, types.KBQuotaLimitKey, "", types.DefaultKBQuota)
	if limit < 1 {
		limit = types.DefaultKBQuota
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// All spaces and workers serialize on the same user row. Count in a
		// separate statement after acquiring the lock, inside the insert transaction.
		var user types.User
		if err := tx.Clauses(forUpdateClause()).Select("id", "is_system_admin").
			Where("id = ?", kb.CreatorID).Take(&user).Error; err != nil {
			return err
		}
		if !user.IsSystemAdmin {
			var used int64
			err := tx.Model(&types.KnowledgeBase{}).
				Joins("JOIN tenants ON tenants.id = knowledge_bases.tenant_id AND tenants.deleted_at IS NULL").
				Where("knowledge_bases.creator_id = ? AND knowledge_bases.is_temporary IS NOT TRUE", user.ID).
				Count(&used).Error
			if err != nil {
				return err
			}
			if used >= limit {
				return kbQuotaExceeded(ctx, used, limit)
			}
		}
		return NewKnowledgeBaseRepository(tx).CreateKnowledgeBase(ctx, kb)
	})
}

// ErrKBQuotaExceeded identifies a permanent clone rejection, distinct from a
// transient database failure that should be retried.
const ErrKBQuotaExceeded apperrors.ErrorCode = 2500

func kbQuotaExceeded(ctx context.Context, used, limit int64) *apperrors.AppError {
	message := "Knowledge base limit reached across all workspaces (%d/%d). Delete a knowledge base or contact the system administrator."
	switch types.LanguageFromContextOrDefault(ctx) {
	case "zh", "zh-CN", "zh-Hans":
		message = "已达到跨工作空间的知识库数量上限（%d/%d）。请删除不再使用的知识库，或联系系统管理员调整上限。"
	case "zh-TW", "zh-Hant":
		message = "已達跨工作空間的知識庫數量上限（%d/%d）。請刪除不再使用的知識庫，或聯絡系統管理員調整上限。"
	case "ja", "ja-JP":
		message = "全ワークスペースのナレッジベース上限に達しました（%d/%d）。不要なものを削除するか、システム管理者にご相談ください。"
	case "ko", "ko-KR":
		message = "전체 워크스페이스의 지식 베이스 한도에 도달했습니다(%d/%d). 불필요한 항목을 삭제하거나 시스템 관리자에게 문의하세요."
	case "ru", "ru-RU":
		message = "Достигнут лимит баз знаний во всех пространствах (%d/%d). Удалите ненужную базу или обратитесь к системному администратору."
	}
	return &apperrors.AppError{
		Code: ErrKBQuotaExceeded, HTTPCode: http.StatusConflict,
		Message: fmt.Sprintf(message, used, limit),
		Details: map[string]int64{"used": used, "limit": limit},
	}
}
