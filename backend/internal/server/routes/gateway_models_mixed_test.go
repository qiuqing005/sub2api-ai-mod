package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayRoutesMixedModelsStandardCodexAndPinned(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, pinned := range []bool{false, true} {
		name := "configured"
		if pinned {
			name = "pinned"
		}
		t.Run(name, func(t *testing.T) {
			repo := &pinnedModelsRoutesRepository{
				account: service.Account{
					ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true,
					Credentials: map[string]any{"api_key": "fixture-only", "base_url": "https://models.example/v1"},
				},
				others: []service.Account{
					{ID: 50, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true},
					{ID: 49, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true,
						Credentials: map[string]any{"model_mapping": map[string]any{"grok-4.7": "grok-4.7"}}},
					{ID: 8, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true,
						Credentials: map[string]any{"model_mapping": map[string]any{"unpinned-native": "gpt-5.6-sol"}}},
				},
			}
			upstream := &pinnedModelsRoutesUpstream{}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			openAI := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg,
				nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
			gateway := service.NewGatewayService(repo,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			h := &handler.Handlers{
				Gateway:       handler.NewGatewayHandler(gateway, openAI, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, cfg, nil),
				OpenAIGateway: handler.NewOpenAIGatewayHandler(openAI, nil, nil, nil, nil, nil, nil, nil, cfg),
				AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
			}
			group := &service.Group{ID: 14, Platform: service.PlatformOpenAI,
				CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{Enabled: pinned, AccountIDs: []int64{7}}}
			router := gin.New()
			RegisterGatewayRoutes(router, h, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
				c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
				c.Next()
			}), nil, nil, nil, nil, nil, cfg)
			request := func(path, etag string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("If-None-Match", etag)
				router.ServeHTTP(w, req)
				return w
			}
			for _, path := range []string{"/v1/models", "/models"} {
				response := request(path, "")
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), `"id":"claude-opus-5-5"`)
				require.Contains(t, response.Body.String(), `"id":"grok-4.7"`)
				if pinned {
					require.Contains(t, response.Body.String(), `"id":"ordinary-upstream-model"`)
					require.NotContains(t, response.Body.String(), "unpinned-native")
					require.Equal(t, http.StatusNotModified, request(path, response.Header().Get("ETag")).Code)
				} else {
					require.Contains(t, response.Body.String(), "unpinned-native")
				}
				retrieved := request(path+"/claude-opus-5-5", response.Header().Get("ETag"))
				require.Equal(t, http.StatusOK, retrieved.Code, retrieved.Body.String())
			}
			for _, path := range []string{"/v1/models?client_version=" + service.CodexCanonicalClientVersion(), "/models?client_version=" + service.CodexCanonicalClientVersion(), "/backend-api/codex/models"} {
				response := request(path, "")
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), `"slug":"claude-opus-5-5"`)
				require.Contains(t, response.Body.String(), `"slug":"grok-4.7"`)
				if pinned {
					require.NotContains(t, response.Body.String(), "unpinned-native")
				}
				require.Equal(t, http.StatusNotModified, request(path, response.Header().Get("ETag")).Code)
			}
			before := request("/v1/models", "")
			group.ModelAllowlist = service.GroupModelAllowlist{Enabled: true, Models: []string{"grok-4.7", "claude-opus-5-5", "missing"}}
			after := request("/v1/models", before.Header().Get("ETag"))
			require.Equal(t, http.StatusOK, after.Code)
			var filtered struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(after.Body.Bytes(), &filtered))
			require.Len(t, filtered.Data, 2)
			require.Equal(t, "grok-4.7", filtered.Data[0].ID)
			require.Equal(t, "claude-opus-5-5", filtered.Data[1].ID)

			server := httptest.NewServer(router)
			t.Cleanup(server.Close)
			live, err := server.Client().Get(server.URL + "/v1/models")
			require.NoError(t, err)
			defer live.Body.Close()
			require.Equal(t, http.StatusOK, live.StatusCode)
			require.NoError(t, json.NewDecoder(live.Body).Decode(&filtered))
			require.Len(t, filtered.Data, 2)
			require.Equal(t, "claude-opus-5-5", filtered.Data[1].ID)
		})
	}
}
