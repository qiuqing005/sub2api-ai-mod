package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func mixedModelAccountsForTest() []service.Account {
	return []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.6-sol": "gpt-5.6-sol"}}},
		{ID: 2, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
		{ID: 3, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"grok-4.7": "grok-4.7", "grok-imagine-image-2.0": "grok-imagine-image-2.0"}}},
		{ID: 4, Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"model_mapping": map[string]any{"kimi-k3": "kimi-k3"}}},
	}
}

func TestGatewayModels_MixedOrdinaryGroupListsAllLinkedPlatforms(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini, service.PlatformGrok} {
		t.Run(platform, func(t *testing.T) {
			const groupID int64 = 14
			h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
				groupID: mixedModelAccountsForTest(),
				99: {{ID: 99, Platform: service.PlatformOpenAI,
					Credentials: map[string]any{"model_mapping": map[string]any{"other-group-only": "gpt-5.6-sol"}}}},
			}})
			for range 2 {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
					Group: &service.Group{ID: groupID, Platform: platform},
				})
				h.Models(c)
				require.Equal(t, http.StatusOK, rec.Code)
				var got gatewayModelsResponseForTest
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
				ids := modelIDsForTest(got.Data)
				for _, id := range []string{"gpt-5.6-sol", "claude-opus-5-5", "grok-4.7", "kimi-k3"} {
					require.Contains(t, ids, id)
				}
				for _, id := range []string{"gpt-5.5", "grok-4.6", "gemini-2.5-flash", "other-group-only"} {
					require.NotContains(t, ids, id)
				}
				for _, model := range got.Data {
					require.Equal(t, "model", model.Object)
					if model.ID == "claude-opus-5-5" {
						require.Equal(t, service.PlatformAnthropic, model.OwnedBy)
					}
					if model.ID == "grok-4.7" {
						require.True(t, model.SupportsReasoningEffort)
					}
				}
			}
		})
	}
}

func TestGatewayModels_MixedGroupAllowlistAndRetrieval(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 14
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: mixedModelAccountsForTest(),
	}})
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI,
		ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"grok-4.7", "claude-opus-5-5", "unavailable-model"}}}
	for _, model := range []string{"", "claude-opus-5-5", "kimi-k3"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+model, nil)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: group})
		if model != "" {
			c.Params = gin.Params{{Key: "model", Value: model}}
		}
		h.Models(c)
		if model == "kimi-k3" {
			require.Equal(t, http.StatusNotFound, rec.Code)
			continue
		}
		require.Equal(t, http.StatusOK, rec.Code)
		if model == "" {
			var got gatewayModelsResponseForTest
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, []string{"grok-4.7", "claude-opus-5-5"}, modelIDsForTest(got.Data))
		} else {
			var got gatewayModelItemForTest
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, model, got.ID)
		}
	}
}

func TestGatewayModels_MixedChannelRestriction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 14
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI,
		ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"grok-4.7", "kimi-k3"}}}
	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			BillingModelSource: service.BillingModelSourceRequested,
			ModelPricing:       []service.ChannelModelPricing{{Platform: group.Platform, Models: []string{"grok-4.7", "gpt-5.6-sol"}}},
		}},
		platforms: map[int64]string{groupID: group.Platform},
	}, nil, nil, nil, nil)
	h := newGatewayModelsHandlerWithChannel(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: mixedModelAccountsForTest(),
	}}, channels)
	get := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+id, nil)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: group})
		c.Params = gin.Params{{Key: "model", Value: id}}
		h.Models(c)
		return rec
	}
	rec := get("")
	require.Equal(t, http.StatusOK, rec.Code)
	var list gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Equal(t, []string{"grok-4.7"}, modelIDsForTest(list.Data))
	require.True(t, list.Data[0].SupportsReasoningEffort)
	require.Equal(t, http.StatusNotFound, get("kimi-k3").Code)
	require.Equal(t, http.StatusNotFound, get("gpt-5.6-sol").Code)
}

func TestGatewayCodexModels_MixedOrdinaryGroupUsesAllPlatforms(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 14
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: mixedModelAccountsForTest(),
	}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/models?client_version=0.147.0", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok},
	})
	h.CodexModels(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var got codexModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	ids := codexModelSlugsForTest(got.Models)
	for _, id := range []string{"gpt-5.6-sol", "claude-opus-5-5", "grok-4.7", "kimi-k3"} {
		require.Contains(t, ids, id)
	}
	require.NotContains(t, ids, "grok-imagine-image-2.0")
	require.NotEmpty(t, rec.Header().Get("ETag"))
}
