package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type quotaCreateService struct {
	interfaces.KnowledgeBaseService
	received *types.KnowledgeBase
}

func (s *quotaCreateService) CreateKnowledgeBase(_ context.Context, kb *types.KnowledgeBase) (*types.KnowledgeBase, error) {
	s.received = kb
	return nil, &apperrors.AppError{
		Code: repository.ErrKBQuotaExceeded, HTTPCode: http.StatusConflict, Message: "limit (5/5)",
	}
}

func TestKBQuotaPublicCreate(t *testing.T) {
	s := &quotaCreateService{}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/knowledge-bases", strings.NewReader(
		`{"name":"regular","is_temporary":true,"creator_id":"admin","deleted_at":"2026-01-01T00:00:00Z"}`))
	newCreateKBRouter(s).ServeHTTP(w, req)
	require.NotNil(t, s.received)
	require.False(t, s.received.IsTemporary)
	require.False(t, s.received.DeletedAt.Valid)
	require.Empty(t, s.received.CreatorID)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "5/5")
}
