package service

import (
	"context"
	"errors"
	"testing"
	"time"

	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

func TestBuildGroupConfiguredCodexModelsManifestIncludesOtherPlatforms(t *testing.T) {
	const groupID int64 = 14
	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{
		byGroup: map[int64][]Account{groupID: {
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.6-sol": "gpt-5.6-sol"}}},
			{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeOAuth},
			{ID: 3, Platform: PlatformGrok, Type: AccountTypeOAuth,
				Credentials: map[string]any{"model_mapping": map[string]any{"grok-4.7": "grok-4.7"}}},
			{ID: 4, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"model_mapping": map[string]any{"kimi-k3": "kimi-k3"}}},
		}},
	}}
	group := &Group{ID: groupID, Platform: PlatformOpenAI}
	manifest, configured, err := svc.BuildGroupConfiguredCodexModelsManifest(context.Background(), group, "")
	require.NoError(t, err)
	require.True(t, configured)
	ids := codexManifestModelSlugs(t, manifest.Body)
	for _, id := range []string{"gpt-5.6-sol", "claude-opus-5-5", "grok-4.7", "kimi-k3"} {
		require.Contains(t, ids, id)
	}
	require.NotContains(t, ids, "gpt-5.5")
	require.NotContains(t, ids, "gemini-2.5-flash")

	cached, configured, err := svc.BuildGroupConfiguredCodexModelsManifest(context.Background(), group, manifest.ETag)
	require.NoError(t, err)
	require.True(t, configured)
	require.True(t, cached.NotModified)

	group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"claude-opus-5-5", "kimi-k3", "unavailable"}}
	filtered, configured, err := svc.BuildGroupConfiguredCodexModelsManifest(context.Background(), group, manifest.ETag)
	require.NoError(t, err)
	require.True(t, configured)
	require.False(t, filtered.NotModified)
	require.ElementsMatch(t, []string{"claude-opus-5-5", "kimi-k3"}, codexManifestModelSlugs(t, filtered.Body))
}

func TestGroupModelCatalogCacheIsolationAndInvalidation(t *testing.T) {
	const groupID int64 = 14
	repo := &countingCodexModelsAccountRepo{accounts: []Account{
		{Platform: PlatformAnthropic, Type: AccountTypeOAuth},
	}}
	svc := &GatewayService{accountRepo: repo, modelsListCache: gocache.New(time.Minute, time.Minute), modelsListCacheTTL: time.Minute}
	ctx := context.Background()
	catalog, err := svc.GetGroupModelCatalog(ctx, groupID)
	require.NoError(t, err)
	require.Contains(t, catalog.ModelIDs(true), "claude-opus-5-5")
	catalog[PlatformAnthropic][0] = "mutated"
	delete(catalog, PlatformAnthropic)
	cached, err := svc.GetGroupModelCatalog(ctx, groupID)
	require.NoError(t, err)
	require.NotContains(t, cached.ModelIDs(true), "mutated")
	require.Contains(t, cached.ModelIDs(true), "claude-opus-5-5")
	require.EqualValues(t, 1, repo.calls.Load())

	repo.accounts = []Account{{Platform: PlatformGrok, Credentials: map[string]any{"model_mapping": map[string]any{"grok-4.7": "grok-4.7"}}}}
	otherGroup, err := svc.GetGroupModelCatalog(ctx, groupID+1)
	require.NoError(t, err)
	require.Equal(t, []string{"grok-4.7"}, otherGroup.ModelIDs(true))
	id := int64(groupID)
	svc.InvalidateAvailableModelsCache(&id, PlatformAnthropic)
	updated, err := svc.GetGroupModelCatalog(ctx, groupID)
	require.NoError(t, err)
	require.Equal(t, []string{"grok-4.7"}, updated.ModelIDs(true))
	require.EqualValues(t, 3, repo.calls.Load())

	repo.accounts = nil
	svc.InvalidateAvailableModelsCache(nil, PlatformGrok)
	empty, err := svc.GetGroupModelCatalog(ctx, groupID)
	require.NoError(t, err)
	require.Empty(t, empty)
	require.EqualValues(t, 4, repo.calls.Load())
	svc.InvalidateAvailableModelsCache(&id, "")
	repo.err = errors.New("database unavailable")
	_, err = svc.GetGroupModelCatalog(ctx, groupID)
	require.Error(t, err)
}

func TestGroupModelCatalogPreservesAccountRestrictions(t *testing.T) {
	accounts := []Account{
		{Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"claude-selected": "claude-opus-5-5"}}},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"stale": "stale"}},
			Extra:       map[string]any{"openai_passthrough": true}},
		{Platform: PlatformOpenCodeGo},
		{Platform: PlatformTypeSafe},
	}
	catalog := groupModelCatalogForAccounts(accounts)
	require.Contains(t, catalog.ModelIDs(true), "claude-selected")
	require.NotContains(t, catalog.ModelIDs(true), "claude-opus-5-5")
	require.Contains(t, catalog.ModelIDs(true), "gpt-5.6-sol")
	require.NotContains(t, catalog.ModelIDs(true), "stale")
	require.Empty(t, catalog[PlatformOpenCodeGo])
	require.Contains(t, catalog.ModelIDs(true), "jev-latest")
	require.NotContains(t, catalog.ModelIDs(false), "jev-latest")

	accounts = append(accounts, Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth})
	catalog = groupModelCatalogForAccounts(accounts)
	require.Contains(t, catalog.ModelIDs(true), "claude-selected")
	require.Contains(t, catalog.ModelIDs(true), "claude-opus-5-5")
}

func TestMixedCodexCatalogExpandsSelectedForeignWildcardWithoutPublishingPatterns(t *testing.T) {
	accounts := []Account{
		{Platform: PlatformOpenAI, Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.6-sol": "gpt-5.6-sol"}}},
		{Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"claude-*": "claude-opus-5-5"}}},
	}
	group := &Group{Platform: PlatformOpenAI, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-opus-5-5"}}}
	models := openAIConfiguredCodexModelIDsForGroup(accounts, group)
	require.Contains(t, models, "claude-opus-5-5")
	require.NotContains(t, models, "claude-*")
}

func TestMixedCodexCatalogUsesForeignAliasMetadata(t *testing.T) {
	const groupID int64 = 14
	svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{
		groupID: {
			{Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			{Platform: PlatformAnthropic, Type: AccountTypeOAuth,
				Credentials: map[string]any{"model_mapping": map[string]any{"private-opus": "claude-opus-5-5"}}},
		},
	}}}
	group := &Group{ID: groupID, Platform: PlatformOpenAI}
	actual, err := svc.BuildCodexModelsManifestForGroup(context.Background(), group, "", []string{"private-opus"})
	require.NoError(t, err)
	expected, err := BuildCodexModelsManifest([]string{"claude-opus-5-5"})
	require.NoError(t, err)
	got := decodeCodexManifestModels(t, actual)
	want := decodeCodexManifestModels(t, expected)
	require.Equal(t, "private-opus", got[0]["slug"])
	require.Equal(t, effortsFromManifestModel(t, want[0]), effortsFromManifestModel(t, got[0]))
	require.Equal(t, want[0]["context_window"], got[0]["context_window"])
}

func TestMergedMixedCodexCatalogPreservesAliasMetadataAndExcludesMediaAliases(t *testing.T) {
	const groupID int64 = 14
	for _, pinned := range []bool{false, true} {
		name := "configured"
		if pinned {
			name = "pinned"
		}
		t.Run(name, func(t *testing.T) {
			svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{
				byGroup: map[int64][]Account{groupID: {
					{Platform: PlatformOpenAI, Type: AccountTypeOAuth},
					{Platform: PlatformAnthropic, Type: AccountTypeOAuth,
						Credentials: map[string]any{"model_mapping": map[string]any{"private-opus": "claude-opus-5-5"}}},
					{Platform: PlatformGrok, Type: AccountTypeOAuth,
						Credentials: map[string]any{"model_mapping": map[string]any{"private-image": "grok-imagine-image-2.0"}}},
				}},
			}}
			group := &Group{ID: groupID, Platform: PlatformOpenAI,
				CodexModelsManifestConfig: GroupCodexModelsManifestConfig{Enabled: pinned}}
			original := []byte(`{"models":[{"slug":"upstream-native","context_window":98765,"upstream_field":"keep"}]}`)
			manifest := &OpenAIModelsResponse{Body: original}
			require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), group, manifest, ""))
			require.Contains(t, codexManifestModelSlugs(t, manifest.Body), "private-opus")
			require.NotContains(t, codexManifestModelSlugs(t, manifest.Body), "private-image")
			got := decodeCodexManifestModels(t, manifest.Body)
			expected, err := BuildCodexModelsManifest([]string{"claude-opus-5-5"})
			require.NoError(t, err)
			want := decodeCodexManifestModels(t, expected)[0]
			for _, model := range got {
				switch model["slug"] {
				case "private-opus":
					require.Equal(t, effortsFromManifestModel(t, want), effortsFromManifestModel(t, model))
					require.Equal(t, want["context_window"], model["context_window"])
				case "upstream-native":
					require.Equal(t, float64(98765), model["context_window"])
					require.Equal(t, "keep", model["upstream_field"])
				}
			}
			cached := &OpenAIModelsResponse{Body: original}
			require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), group, cached, manifest.ETag))
			require.True(t, cached.NotModified)
		})
	}
}
