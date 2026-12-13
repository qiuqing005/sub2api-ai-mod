package service

import (
	"context"
	"sort"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const groupModelCatalogCachePlatform = "group-catalog"

// GroupModelCatalog contains only models contributed by linked, schedulable
// accounts. A platform may be present with no discoverable model IDs.
type GroupModelCatalog map[string][]string

func (c GroupModelCatalog) HasOtherPlatform(platform string) bool {
	for candidate := range c {
		if candidate != platform {
			return true
		}
	}
	return false
}

func (c GroupModelCatalog) ModelIDs(includeSystemOne bool) []string {
	var models []string
	for platform, ids := range c {
		if platform != PlatformTypeSafe || includeSystemOne {
			models = append(models, ids...)
		}
	}
	return dedupeAndSortModelIDs(models)
}

// ModelOwners resolves a whole listing together. Only wildcard entries need
// a match against each requested ID. Literal membership is a map lookup.
func (c GroupModelCatalog) ModelOwners(models []string) map[string]string {
	exact := make(map[string]string)
	patterns := make(GroupModelCatalog)
	addOwner := func(current, platform string) string {
		if current != "" && current != platform {
			return "sub2api"
		}
		return platform
	}
	for platform, ids := range c {
		for _, id := range ids {
			if strings.Contains(id, "*") {
				patterns[platform] = append(patterns[platform], id)
				continue
			}
			key := strings.ToLower(id)
			exact[key] = addOwner(exact[key], platform)
		}
	}
	owners := make(map[string]string, len(models))
	for _, model := range models {
		owner := exact[strings.ToLower(model)]
		for platform, ids := range patterns {
			if platform == owner || owner == "sub2api" {
				continue
			}
			for _, id := range ids {
				if groupAllowlistPatternMatches(id, model) {
					owner = addOwner(owner, platform)
					break
				}
			}
		}
		owners[model] = owner
	}
	return owners
}

func cloneGroupModelCatalog(catalog GroupModelCatalog) GroupModelCatalog {
	copy := make(GroupModelCatalog, len(catalog))
	for platform, ids := range catalog {
		copy[platform] = cloneStringSlice(ids)
	}
	return copy
}

func (s *GatewayService) GetGroupModelCatalog(ctx context.Context, groupID int64) (GroupModelCatalog, error) {
	if s == nil || s.accountRepo == nil || groupID <= 0 {
		return nil, nil
	}
	key := modelsListCacheKey(&groupID, groupModelCatalogCachePlatform)
	if s.modelsListCache != nil {
		if cached, found := s.modelsListCache.Get(key); found {
			if catalog, ok := cached.(GroupModelCatalog); ok {
				return cloneGroupModelCatalog(catalog), nil
			}
		}
	}
	accounts, err := s.accountRepo.ListSchedulableByGroupID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	catalog := groupModelCatalogForAccounts(accounts)
	if s.modelsListCache != nil {
		s.modelsListCache.Set(key, cloneGroupModelCatalog(catalog), s.modelsListCacheTTL)
	}
	return catalog, nil
}

func groupModelCatalogForAccounts(accounts []Account) GroupModelCatalog {
	catalog := make(GroupModelCatalog)
	for i := range accounts {
		account := &accounts[i]
		platform := strings.TrimSpace(account.Platform)
		if !isConcreteRequestPlatform(platform) {
			continue
		}
		catalog[platform] = append(catalog[platform], accountCatalogModelIDs(account)...)
	}
	for platform, ids := range catalog {
		catalog[platform] = dedupeAndSortModelIDs(ids)
	}
	return catalog
}

func accountCatalogModelIDs(account *Account) []string {
	if account.IsTypeSafe() {
		return []string{typesafe.JevLatestModel}
	}
	if mapping := account.GetModelMapping(); len(mapping) > 0 && !account.IsOpenAIPassthroughEnabled() {
		models := make([]string, 0, len(mapping))
		for id := range mapping {
			if id = strings.TrimSpace(id); id != "" {
				models = append(models, id)
			}
		}
		sort.Strings(models)
		return models
	}
	switch account.Platform {
	case PlatformOpenAI:
		return openai.DefaultModelIDs()
	case PlatformAnthropic:
		return claude.DefaultModelIDs()
	case PlatformGrok:
		return xai.DefaultModelIDs()
	case PlatformGemini:
		models := geminicli.DefaultModels
		if account.IsOAuth() && account.IsGeminiGoogleOne() {
			models = geminicli.GoogleOneModels
		}
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
		return ids
	case PlatformAntigravity:
		models := antigravity.DefaultModels()
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
		return ids
	default:
		// Multi-protocol providers require an account mapping; never label
		// another provider's default catalogue as one of their models.
		return nil
	}
}
