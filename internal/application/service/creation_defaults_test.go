package service

import (
	"context"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"testing"
)

type creationSettings struct {
	interfaces.SystemSettingService
}

func (creationSettings) GetBool(context.Context, string, string, bool) bool       { return true }
func (creationSettings) GetString(context.Context, string, string, string) string { return "writer" }

type creationModels struct{ interfaces.ModelService }

func (creationModels) ListModels(context.Context) ([]*types.Model, error) {
	return []*types.Model{{ID: "private", Name: "writer", Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive},
		{ID: "public", Name: "writer", Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive, IsBuiltin: true}}, nil
}
func TestCreationDefaults(t *testing.T) {
	ctx := context.Background()
	svc := knowledgeBaseService{settings: creationSettings{}, modelService: creationModels{}}
	kb := &types.KnowledgeBase{Type: "document"}
	kb.ChunkingConfig.ParserEngineRules = []types.ParserEngineRule{{FileTypes: []string{" .PDF ", "docx"}, Engine: "anydoc"}}
	svc.applyCreationDefaults(ctx, kb, true)
	require.Nil(t, kb.WikiConfig)
	require.Len(t, kb.ChunkingConfig.ParserEngineRules, 2)
	require.Equal(t, []string{"png", "jpg", "jpeg"}, kb.ChunkingConfig.ParserEngineRules[1].FileTypes)
	kb.IndexingStrategy.WikiEnabled = true
	svc.applyCreationDefaults(ctx, kb, false)
	require.Equal(t, "public", kb.WikiConfig.SynthesisModelID)
	kb.WikiConfig.SynthesisModelID = "chosen"
	svc.applyCreationDefaults(ctx, kb, true)
	require.Equal(t, "chosen", kb.WikiConfig.SynthesisModelID)
	require.Len(t, kb.ChunkingConfig.ParserEngineRules, 2)
	for _, k := range []*types.KnowledgeBase{{IsTemporary: true}, {Type: "faq"}} {
		svc.applyCreationDefaults(ctx, k, true)
		require.Empty(t, k.ChunkingConfig.ParserEngineRules)
	}
}

func TestCreationDefaultsConfigPrecedence(t *testing.T) {
	ctx := context.Background()
	t.Setenv("WEKNORA_DOCUMENT_MINERU", "true")
	t.Setenv("WEKNORA_WIKI_SYNTHESIS_MODEL", "one")
	settings := quotaTestSettings(nil)
	require.Equal(t, CreationDefaults{true, "one"}, ResolveCreationDefaults(ctx, settings))
	settings.cache[documentMinerU] = &types.SystemSetting{Key: documentMinerU, Value: types.JSON("false"), LastModifiedBy: "admin"}
	require.False(t, ResolveCreationDefaults(ctx, settings).MinerU)
	svc := knowledgeBaseService{settings: creationSettings{}}
	kb := &types.KnowledgeBase{}
	kb.ChunkingConfig.ParserEngineRules = []types.ParserEngineRule{}
	svc.applyCreationDefaults(ctx, kb, true)
	require.Empty(t, kb.ChunkingConfig.ParserEngineRules)
	rules := []types.ParserEngineRule{{FileTypes: []string{"docx"}, Engine: "anydoc"}}
	rules = fillParser(rules, "mineru", "pdf")
	require.Equal(t, rules, fillParser(rules, "paddleocr_vl", "pdf"))
	require.Equal(t, "anydoc", rules[0].Engine)
}
