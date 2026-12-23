package handler

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (h *GatewayHandler) modelCatalogForGroup(ctx context.Context, groupID int64, platform string) (service.GroupModelCatalog, error) {
	catalog, err := h.gatewayService.GetGroupModelCatalog(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if _, hasAntigravity := catalog[service.PlatformAntigravity]; hasAntigravity && platform == service.PlatformGemini {
		// Keep the existing opt-in Gemini bridge; this account flag must not
		// become ineffective just because another platform joins the group.
		delete(catalog, service.PlatformAntigravity)
		catalog[service.PlatformGemini] = mergeModelIDs(
			catalog[service.PlatformGemini],
			h.gatewayService.GetAvailableModels(ctx, &groupID, service.PlatformGemini),
		)
	}
	return catalog, nil
}

func mixedModelListItems(catalog service.GroupModelCatalog, modelIDs []string) []any {
	models := make([]any, 0, len(modelIDs))
	owners := catalog.ModelOwners(modelIDs)
	var grokIDs []string
	for _, id := range modelIDs {
		if owners[id] == service.PlatformGrok {
			grokIDs = append(grokIDs, id)
		}
	}
	var grokItems []grokModelListItem
	if len(grokIDs) > 0 {
		grokItems = grokModelListItems(grokIDs)
	}
	for _, id := range modelIDs {
		platform := owners[id]
		if platform == service.PlatformGrok {
			models = append(models, grokItems[0])
			grokItems = grokItems[1:]
			continue
		}
		models = append(models, openai.Model{
			ID: id, Object: "model", Created: 1704067200, OwnedBy: platform,
			Type: "model", DisplayName: id,
		})
	}
	return models
}

// Supplement only foreign platforms: pinned OpenAI discovery still decides
// exactly which OpenAI accounts and upstream metadata form the native catalogue.
func supplementPinnedMixedModels(body []byte, catalog service.GroupModelCatalog, group *service.Group, filter service.ChannelModelFilter) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	var models []json.RawMessage
	if err := json.Unmarshal(envelope["data"], &models); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(models))
	for _, raw := range models {
		var model struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, err
		}
		seen[model.ID] = struct{}{}
	}
	catalog = maps.Clone(catalog)
	delete(catalog, service.PlatformOpenAI)
	modelIDs := catalog.ModelIDs(true)
	if group.ModelAllowlistEnabled() {
		modelIDs = group.ModelAllowlist.FilterForListing(modelIDs)
	}
	// Pinned discovery already filtered native entries; apply the same rule to additions.
	modelIDs = filter.FilterIDs(modelIDs)
	missing := make([]string, 0, len(modelIDs))
	for _, id := range modelIDs {
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		missing = append(missing, id)
	}
	for _, item := range mixedModelListItems(catalog, missing) {
		raw, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		models = append(models, raw)
	}
	if group.ModelAllowlistEnabled() {
		byID := make(map[string]json.RawMessage, len(models))
		ids := make([]string, 0, len(models))
		for _, raw := range models {
			var model struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &model); err != nil {
				return nil, err
			}
			byID[model.ID] = raw
			ids = append(ids, model.ID)
		}
		models = make([]json.RawMessage, 0, len(ids))
		for _, id := range group.ModelAllowlist.FilterForListing(ids) {
			models = append(models, byID[id])
		}
	}
	var err error
	envelope["data"], err = json.Marshal(models)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}
