package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDeriveAuditAction(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   string
	}{
		{"PUT", "/api/v1/admin/accounts/:id", "admin.accounts.update"},
		{"POST", "/api/v1/admin/accounts", "admin.accounts.create"},
		{"DELETE", "/api/v1/admin/backups/:id", "admin.backups.delete"},
		{"GET", "/api/v1/admin/users/:id/api-keys", "admin.users.api_keys.read"},
		{"GET", "/api/v1/admin/risk-control/logs/:log_id/input", "admin.risk_control.logs.input.read"},
		{"POST", "/api/v1/admin/redeem-codes/batch", "admin.redeem_codes.batch.create"},
	}
	for _, tc := range cases {
		if got := deriveAuditAction(tc.method, tc.path); got != tc.want {
			t.Fatalf("deriveAuditAction(%q, %q) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
	require.Equal(t,
		"admin.risk_control.logs.input.read",
		auditSensitiveReads["GET /api/v1/admin/risk-control/logs/:log_id/input"],
	)
}

type auditCaptureRepository struct {
	mu             sync.Mutex
	logs           []*service.AuditLog
	insertAttempts []*service.AuditLog
	insertCalls    int
	batchCalls     int
	insertErr      error
	batchErr       error
	insertHook     func(*service.AuditLog)
}

func (r *auditCaptureRepository) BatchInsert(_ context.Context, logs []*service.AuditLog) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.batchCalls++
	if r.batchErr != nil {
		return 0, r.batchErr
	}
	r.logs = append(r.logs, logs...)
	return int64(len(logs)), nil
}
func (r *auditCaptureRepository) Insert(_ context.Context, log *service.AuditLog) error {
	r.mu.Lock()
	r.insertCalls++
	r.insertAttempts = append(r.insertAttempts, log)
	insertErr := r.insertErr
	insertHook := r.insertHook
	if insertErr == nil {
		r.logs = append(r.logs, log)
	}
	r.mu.Unlock()
	if insertHook != nil {
		insertHook(log)
	}
	return insertErr
}
func (r *auditCaptureRepository) List(context.Context, *service.AuditLogFilter) (*service.AuditLogList, error) {
	return &service.AuditLogList{}, nil
}
func (r *auditCaptureRepository) GetByID(context.Context, int64) (*service.AuditLog, error) {
	return nil, service.ErrAuditLogNotFound
}
func (r *auditCaptureRepository) Count(context.Context) (int64, error) { return 0, nil }
func (r *auditCaptureRepository) TruncateAll(context.Context) error    { return nil }
func (r *auditCaptureRepository) DeleteBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func (r *auditCaptureRepository) snapshot() ([]*service.AuditLog, []*service.AuditLog, int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*service.AuditLog(nil), r.logs...),
		append([]*service.AuditLog(nil), r.insertAttempts...),
		r.insertCalls,
		r.batchCalls
}

func newAuditMiddlewareTestRouter(repository *auditCaptureRepository) (*gin.Engine, *service.AuditLogService) {
	gin.SetMode(gin.TestMode)
	auditService := service.NewAuditLogService(repository, nil)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
		c.Set(string(ContextKeyUserRole), "admin")
		c.Set(ContextKeyAuthEmail, "admin@example.test")
		c.Next()
	})
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
	return router, auditService
}

func registerRiskControlInputRoute(router *gin.Engine, status int, body gin.H) {
	router.GET("/api/v1/admin/risk-control/logs/:log_id/input", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.JSON(status, body)
	})
}

func TestRiskControlLogInputReadSyncPersistsBeforeRawResponse(t *testing.T) {
	const (
		rawPromptCanary = "raw-prompt-canary-sync-success"
		excerptCanary   = "excerpt-canary-sync-success"
	)

	repository := &auditCaptureRepository{}
	router, auditService := newAuditMiddlewareTestRouter(repository)
	registerRiskControlInputRoute(router, http.StatusOK, gin.H{
		"data": gin.H{
			"id":      41,
			"content": rawPromptCanary,
			"excerpt": excerptCanary,
		},
	})

	recorder := httptest.NewRecorder()
	repository.insertHook = func(log *service.AuditLog) {
		require.Equal(t, "admin.risk_control.logs.input.read", log.Action)
		require.Zero(t, recorder.Body.Len(), "raw response body must not be released before audit Insert returns")
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/risk-control/logs/41/input", nil)
	router.ServeHTTP(recorder, request)
	auditService.Stop()

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), rawPromptCanary)

	logs, attempts, insertCalls, batchCalls := repository.snapshot()
	require.Len(t, logs, 1)
	require.Len(t, attempts, 1)
	require.Equal(t, 1, insertCalls)
	require.Zero(t, batchCalls)

	entry := logs[0]
	require.Equal(t, "admin.risk_control.logs.input.read", entry.Action)
	require.Equal(t, http.MethodGet, entry.Method)
	require.Equal(t, "/api/v1/admin/risk-control/logs/:log_id/input", entry.Path)
	require.Equal(t, http.StatusOK, entry.StatusCode)
	require.Empty(t, entry.RequestBody)
	require.Equal(t, "admin@example.test", entry.ActorEmail)
	require.NotNil(t, entry.ActorUserID)
	require.EqualValues(t, 77, *entry.ActorUserID)
	require.Equal(t, "admin", entry.ActorRole)
	require.Equal(t, service.AuditAuthMethodJWT, entry.AuthMethod)
	require.Equal(t, map[string]string{"log_id": "41"}, entry.Extra["params"])

	encoded, err := json.Marshal(entry)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), rawPromptCanary)
	require.NotContains(t, string(encoded), excerptCanary)
}

func TestRiskControlLogInputReadFailsClosedWhenSyncAuditInsertFails(t *testing.T) {
	const (
		rawPromptCanary = "raw-prompt-canary-insert-failure"
		excerptCanary   = "excerpt-canary-insert-failure"
	)

	repository := &auditCaptureRepository{insertErr: errors.New("db unavailable")}
	router, auditService := newAuditMiddlewareTestRouter(repository)
	registerRiskControlInputRoute(router, http.StatusOK, gin.H{
		"data": gin.H{
			"id":      42,
			"content": rawPromptCanary,
			"excerpt": excerptCanary,
		},
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/risk-control/logs/42/input", nil)
	router.ServeHTTP(recorder, request)
	auditService.Stop()

	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.NotContains(t, recorder.Body.String(), rawPromptCanary)
	require.NotContains(t, recorder.Body.String(), excerptCanary)

	logs, attempts, insertCalls, batchCalls := repository.snapshot()
	require.Empty(t, logs)
	require.Len(t, attempts, 1)
	require.Equal(t, 1, insertCalls)
	require.Zero(t, batchCalls)
	require.Equal(t, "admin.risk_control.logs.input.read", attempts[0].Action)
	require.Empty(t, attempts[0].RequestBody)

	encoded, err := json.Marshal(attempts[0])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), rawPromptCanary)
	require.NotContains(t, string(encoded), excerptCanary)
}

func TestRiskControlLogInputReadBypassesFullAsyncQueue(t *testing.T) {
	const rawPromptCanary = "raw-prompt-canary-full-queue"

	repository := &auditCaptureRepository{batchErr: errors.New("batch insert should not be used")}
	router, auditService := newAuditMiddlewareTestRouter(repository)
	for i := 0; i < 5000; i++ {
		auditService.Record(&service.AuditLog{Action: "prefill"})
	}
	registerRiskControlInputRoute(router, http.StatusOK, gin.H{
		"data": gin.H{"id": 43, "content": rawPromptCanary},
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/risk-control/logs/43/input", nil)
	router.ServeHTTP(recorder, request)
	auditService.Stop()

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), rawPromptCanary)

	logs, attempts, insertCalls, batchCalls := repository.snapshot()
	require.Len(t, logs, 1)
	require.Len(t, attempts, 1)
	require.Equal(t, 1, insertCalls)
	require.Zero(t, batchCalls)
	require.Equal(t, "admin.risk_control.logs.input.read", logs[0].Action)
}

func TestRiskControlLogInputReadErrorStatusesUseAsyncAuditSemantics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "bad_request", status: http.StatusBadRequest},
		{name: "not_found", status: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository := &auditCaptureRepository{}
			router, auditService := newAuditMiddlewareTestRouter(repository)
			auditService.Start()
			registerRiskControlInputRoute(router, tc.status, gin.H{"message": "no raw input returned"})

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/risk-control/logs/44/input", nil)
			router.ServeHTTP(recorder, request)
			auditService.Stop()

			require.Equal(t, tc.status, recorder.Code)
			require.NotContains(t, recorder.Body.String(), "raw-prompt")

			logs, attempts, insertCalls, batchCalls := repository.snapshot()
			require.Len(t, logs, 1)
			require.Empty(t, attempts)
			require.Zero(t, insertCalls)
			require.Equal(t, 1, batchCalls)
			require.Equal(t, "admin.risk_control.logs.input.read", logs[0].Action)
			require.Equal(t, tc.status, logs[0].StatusCode)
		})
	}
}

func TestOrdinarySensitiveReadAuditRemainsAsync(t *testing.T) {
	repository := &auditCaptureRepository{}
	router, auditService := newAuditMiddlewareTestRouter(repository)
	auditService.Start()
	router.GET("/api/v1/admin/settings/admin-api-key", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"api_key": "admin-api-key-canary"})
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/admin-api-key", nil)
	router.ServeHTTP(recorder, request)
	auditService.Stop()

	require.Equal(t, http.StatusOK, recorder.Code)
	logs, attempts, insertCalls, batchCalls := repository.snapshot()
	require.Len(t, logs, 1)
	require.Empty(t, attempts)
	require.Zero(t, insertCalls)
	require.Equal(t, 1, batchCalls)
	require.Equal(t, "admin.admin_api_key.read", logs[0].Action)
}

func TestPromptAuditAdminOperationsUseOmittedBodiesAndAllowlistedDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repository := &auditCaptureRepository{}
	auditService := service.NewAuditLogService(repository, nil)
	auditService.Start()

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
		c.Set(string(ContextKeyUserRole), "admin")
		c.Next()
	})
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
	router.PUT("/api/v1/admin/prompt-audit/config", func(c *gin.Context) {
		SetAuditExtra(c, map[string]any{
			"result": "failed", "error_code": "prompt_audit_config_conflict", "config_version": int64(9),
			"token": "audit-canary-secret", "raw_prompt": "audit-canary-prompt", "nested": map[string]any{"unsafe": true},
		})
		c.JSON(http.StatusConflict, gin.H{"ok": false})
	})
	router.POST("/api/v1/admin/prompt-audit/endpoints/probe", func(c *gin.Context) {
		SetAuditExtra(c, map[string]any{
			"result": "success", "guard_endpoint_id": "guard-1", "http_status": 200,
			"latency_ms": 12, "token_applied": true,
		})
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPut, "/api/v1/admin/prompt-audit/config", bytes.NewBufferString(`{"expected_config_version":8,"token":"audit-canary-secret"}`)),
		httptest.NewRequest(http.MethodPost, "/api/v1/admin/prompt-audit/endpoints/probe", bytes.NewBufferString(`{"endpoint":{"token":"audit-canary-secret"}}`)),
	} {
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
	}
	auditService.Stop()

	repository.mu.Lock()
	logs := append([]*service.AuditLog(nil), repository.logs...)
	repository.mu.Unlock()
	require.Len(t, logs, 2)

	byAction := make(map[string]*service.AuditLog, len(logs))
	for _, entry := range logs {
		byAction[entry.Action] = entry
		require.Equal(t, "<credential-bearing body omitted>", entry.RequestBody)
		require.NotContains(t, entry.RequestBody, "audit-canary")
		require.NotContains(t, entry.Extra, "token")
		require.NotContains(t, entry.Extra, "raw_prompt")
		require.NotContains(t, entry.Extra, "nested")
	}

	config := byAction["admin.prompt_audit.config.update"]
	require.NotNil(t, config)
	require.Equal(t, http.StatusConflict, config.StatusCode)
	require.Equal(t, "failed", config.Extra["result"])
	require.Equal(t, "prompt_audit_config_conflict", config.Extra["error_code"])
	require.EqualValues(t, 9, config.Extra["config_version"])

	probe := byAction["admin.prompt_audit.endpoint.probe"]
	require.NotNil(t, probe)
	require.Equal(t, http.StatusOK, probe.StatusCode)
	require.Equal(t, "success", probe.Extra["result"])
	require.Equal(t, "guard-1", probe.Extra["guard_endpoint_id"])
	require.Equal(t, true, probe.Extra["token_applied"])
}

func TestPromptAuditMutationAuditRoutesHaveStableActionsAndOmitBodies(t *testing.T) {
	expected := map[string]string{
		"PUT /api/v1/admin/prompt-audit/config":                   "admin.prompt_audit.config.update",
		"POST /api/v1/admin/prompt-audit/endpoints/probe":         "admin.prompt_audit.endpoint.probe",
		"DELETE /api/v1/admin/prompt-audit/events/:id":            "admin.prompt_audit.event.delete",
		"POST /api/v1/admin/prompt-audit/events/batch-delete":     "admin.prompt_audit.events.batch_delete",
		"POST /api/v1/admin/prompt-audit/events/delete-preview":   "admin.prompt_audit.events.delete_preview",
		"POST /api/v1/admin/prompt-audit/events/delete-by-filter": "admin.prompt_audit.events.filter_delete",
	}
	for route, action := range expected {
		require.Equal(t, action, auditActionOverrides[route])
		_, omitted := auditBodyOmittedRoutes[route]
		require.Truef(t, omitted, "%s must not persist its credential or confirmation-bearing body", route)
	}
}

func TestPasskeyLoginAuditUsesCanonicalLoginActionAndOmitsCredentialBody(t *testing.T) {
	route := "POST /api/v1/auth/passkey/login/finish"
	require.Equal(t, service.AuditActionLogin, auditActionOverrides[route])
	require.Contains(t, auditBodyOmittedRoutes, route)
}

// Ollama 会话保存的请求体整体就是浏览器 Cookie 明文，键级脱敏清单曾漏掉裸键
// "session"，必须走整体不入库路径，防止会话凭证长期留存在 audit_logs。
func TestOllamaCloudUsageSessionRouteOmitsAuditBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.Contains(t, auditBodyOmittedRoutes, "PUT /api/v1/admin/accounts/:id/ollama-cloud-usage/session")

	repository := &auditCaptureRepository{}
	auditService := service.NewAuditLogService(repository, nil)
	auditService.Start()

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
		c.Set(string(ContextKeyUserRole), "admin")
		c.Next()
	})
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
	router.PUT("/api/v1/admin/accounts/:id/ollama-cloud-usage/session", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	request := httptest.NewRequest(http.MethodPut, "/api/v1/admin/accounts/7/ollama-cloud-usage/session",
		bytes.NewBufferString(`{"session":"wos-session=audit-canary-cookie; __Secure-authjs.session-token.0=audit-canary-shard"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	auditService.Stop()

	repository.mu.Lock()
	logs := append([]*service.AuditLog(nil), repository.logs...)
	repository.mu.Unlock()
	require.Len(t, logs, 1)
	require.Equal(t, "<credential-bearing body omitted>", logs[0].RequestBody)
	require.NotContains(t, logs[0].RequestBody, "audit-canary")
}

// MCP OAuth 是机器凭证：只读工具同样可以批量读取邮箱等数据，必须全部入审计并带上 grant。
func TestAuditRecordsEveryMCPOAuthReadWithGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repository := &auditCaptureRepository{}
	auditService := service.NewAuditLogService(repository, nil)
	auditService.Start()

	for _, authMethod := range []string{service.AuditAuthMethodMCPOAuth, ""} {
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
			c.Set(string(ContextKeyUserRole), service.RoleAdmin)
			if authMethod != "" {
				c.Set("auth_method", authMethod)
				SetAuditExtra(c, map[string]any{"mcp_grant_id": "grant-1", "mcp_tool": "admin_list_users"})
			}
			c.Next()
		})
		router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
		router.GET("/api/v1/admin/users", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"items": []any{}}) })
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?search=a", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
	}
	auditService.Stop()

	repository.mu.Lock()
	logs := append([]*service.AuditLog(nil), repository.logs...)
	repository.mu.Unlock()
	require.Len(t, logs, 1, "browser reads stay outside the audit log")
	require.Equal(t, service.AuditAuthMethodMCPOAuth, logs[0].AuthMethod)
	require.Equal(t, "admin.users.read", logs[0].Action)
	require.Equal(t, "grant-1", logs[0].Extra["mcp_grant_id"])
	require.Equal(t, "admin_list_users", logs[0].Extra["mcp_tool"])
}
