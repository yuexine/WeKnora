package service

import (
	"context"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"strings"
)

const (
	documentMinerU = "tenant.document_mineru"
	chatMinerU     = "tenant.chat_pdf_mineru"
	wikiModel      = "tenant.wiki_synthesis_model"
)

// CreationDefaults exposes only presentation defaults, never parser credentials.
type CreationDefaults struct {
	MinerU    bool   `json:"mineru"`
	WikiModel string `json:"wiki_model"`
}

func ResolveCreationDefaults(ctx context.Context, settings interfaces.SystemSettingService) CreationDefaults {
	if settings == nil {
		return CreationDefaults{}
	}
	return CreationDefaults{
		MinerU:    settings.GetBool(ctx, documentMinerU, "WEKNORA_DOCUMENT_MINERU", false),
		WikiModel: strings.TrimSpace(settings.GetString(ctx, wikiModel, "WEKNORA_WIKI_SYNTHESIS_MODEL", "")),
	}
}

func parserFor(rules []types.ParserEngineRule, ext string) (string, bool) {
	for _, r := range rules {
		for _, ft := range r.FileTypes {
			if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(ft), "."), ext) {
				return r.Engine, true
			}
		}
	}
	return "", false
}

func fillParser(rules []types.ParserEngineRule, engine string, extensions ...string) []types.ParserEngineRule {
	if engine == "" {
		return rules
	}
	var missing []string
	for _, ext := range extensions {
		if _, set := parserFor(rules, ext); !set {
			missing = append(missing, ext)
		}
	}
	if len(missing) == 0 {
		return rules
	}
	return append(rules, types.ParserEngineRule{FileTypes: missing, Engine: engine})
}

func (s *knowledgeBaseService) applyCreationDefaults(ctx context.Context, kb *types.KnowledgeBase, creating bool) {
	if kb.IsTemporary || (kb.Type != "" && kb.Type != "document") {
		return
	}
	d := ResolveCreationDefaults(ctx, s.settings)
	if creating && d.MinerU {
		rules := kb.ChunkingConfig.ParserEngineRules
		if rules == nil || len(rules) > 0 {
			kb.ChunkingConfig.ParserEngineRules = fillParser(rules, "mineru", "pdf", "png", "jpg", "jpeg")
		}
	}
	if d.WikiModel == "" || !kb.IndexingStrategy.WikiEnabled || s.modelService == nil ||
		(kb.WikiConfig != nil && kb.WikiConfig.SynthesisModelID != "") {
		return
	}
	models, err := s.modelService.ListModels(ctx)
	if err != nil {
		return
	}
	var id string
	for _, m := range models {
		if m != nil && m.IsBuiltin && m.Status == types.ModelStatusActive && m.SupportsType(types.ModelTypeKnowledgeQA) && m.Name == d.WikiModel {
			if id != "" {
				return
			} // Ambiguous aliases retain the standard summary model.
			id = m.ID
		}
	}
	if id != "" {
		if kb.WikiConfig == nil {
			kb.WikiConfig = &types.WikiConfig{}
		}
		kb.WikiConfig.SynthesisModelID = id
	}
}
