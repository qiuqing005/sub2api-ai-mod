package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type diagnosticHandlerRepo struct {
	service.OpsRepository
	saved chan *service.OpsSlowRequestDiagnostic
}

func (r *diagnosticHandlerRepo) InsertSlowRequestDiagnostic(_ context.Context, e *service.OpsSlowRequestDiagnostic) error {
	r.saved <- e
	return nil
}
func (r *diagnosticHandlerRepo) GetSlowRequestDiagnostic(context.Context, string) (*service.OpsSlowRequestDiagnostic, error) {
	return nil, nil
}
func (r *diagnosticHandlerRepo) CleanupSlowRequestDiagnostics(context.Context) error { return nil }

func TestOpsSlowCapturePreservesOriginalBeforeRoutingAndDoesNotCaptureHeaders(t *testing.T) {
	for _, encoding := range []string{"", "gzip", "zstd", "preread"} {
		t.Run("encoding="+encoding, func(t *testing.T) {
			testOpsSlowCaptureOriginal(t, encoding)
		})
	}
}

func testOpsSlowCaptureOriginal(t *testing.T, encoding string) {
	repo := &diagnosticHandlerRepo{saved: make(chan *service.OpsSlowRequestDiagnostic, 1)}
	ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	ops.StartRuntimeSettingsRefresh(context.Background())
	t.Cleanup(ops.StopRuntimeSettingsRefresh)
	router := gin.New()
	original := `{"model":"client-alias","input":"private prompt","stream":true,"max_output_tokens":2048}`
	router.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), ctxkey.RequestID, "server-id")
		ctx = context.WithValue(ctx, ctxkey.ClientRequestID, "client-id")
		c.Request = c.Request.WithContext(ctx)
		finish := beginOpsSlowRequestCapture(c, ops)
		defer finish()
		c.Next()
	})
	router.POST("/v1/responses", func(c *gin.Context) {
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		require.NoError(t, err)
		require.Equal(t, original, string(body))
		c.Set("api_key", &service.APIKey{ID: 1, UserID: 2})
		setOpsRequestContext(c, "client-alias", true)
		service.SetOpsLatencyMs(c, service.OpsRequestToFirstVisibleMsKey, 18000)
		c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"rewritten"}`))
		_, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		require.NoError(t, err)
		c.String(200, "stream survives")
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original))
	switch encoding {
	case "gzip":
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, err := zw.Write([]byte(original))
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(buf.Bytes()))
		req.Header.Set("Content-Encoding", encoding)
	case "zstd":
		zw, err := zstd.NewWriter(nil)
		require.NoError(t, err)
		wire := zw.EncodeAll([]byte(original), nil)
		zw.Close()
		req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
		req.Header.Set("Content-Encoding", encoding)
	case "preread":
		req.Body = pkghttputil.NewPrereadBody([]byte(original))
	}
	req.Header.Set("Authorization", "Bearer secret-header-do-not-save")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, "stream survives", rec.Body.String())
	select {
	case saved := <-repo.saved:
		require.Equal(t, "captured_credentials_redacted", saved.BodyStatus)
		require.EqualValues(t, len(original), saved.BodyBytes)
		zr, err := gzip.NewReader(bytes.NewReader(saved.BodyGZIP))
		require.NoError(t, err)
		body, err := io.ReadAll(zr)
		require.NoError(t, err)
		require.NoError(t, zr.Close())
		require.JSONEq(t, original, string(body))
		all, err := json.Marshal(saved)
		require.NoError(t, err)
		require.NotContains(t, string(all), "secret-header-do-not-save")
		require.Equal(t, "server-id", saved.RequestID)
		require.Equal(t, "client-id", saved.ClientRequestID)
	case <-time.After(2 * time.Second):
		t.Fatal("slow request not captured")
	}
}

func TestOpsSlowCaptureOmitsOversizeAndUnobservedBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		read   bool
		status string
		bytes  int64
	}{
		{"oversize", `{"input":"` + strings.Repeat("x", service.OpsSlowRequestBodyLimit) + `"}`, true, "omitted_body_limit", service.OpsSlowRequestBodyLimit + 12},
		{"not_fully_read", `{} more data`, false, "omitted_incomplete_body", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &diagnosticHandlerRepo{saved: make(chan *service.OpsSlowRequestDiagnostic, 1)}
			ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			ops.StartRuntimeSettingsRefresh(context.Background())
			t.Cleanup(ops.StopRuntimeSettingsRefresh)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.RequestID, "omission-id"))
			c.Set("api_key", &service.APIKey{ID: 1, UserID: 2})
			service.SetOpsLatencyMs(c, service.OpsRequestToFirstVisibleMsKey, 18000)
			finish := beginOpsSlowRequestCapture(c, ops)
			if tc.read {
				got, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
				require.NoError(t, err)
				require.Equal(t, tc.body, string(got))
			} else {
				prefix := make([]byte, 2)
				_, err := io.ReadFull(c.Request.Body, prefix)
				require.NoError(t, err)
				require.JSONEq(t, `{}`, string(prefix))
			}
			finish()
			select {
			case saved := <-repo.saved:
				require.Equal(t, tc.status, saved.BodyStatus)
				require.Equal(t, tc.bytes, saved.BodyBytes)
				require.Empty(t, saved.BodyGZIP)
			case <-time.After(2 * time.Second):
				t.Fatal("body omission was not recorded")
			}
		})
	}
}

func TestOpsSlowCaptureNilServiceIsNoop(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`))
	body := c.Request.Body
	beginOpsSlowRequestCapture(c, nil)()
	require.Equal(t, body, c.Request.Body)
}
