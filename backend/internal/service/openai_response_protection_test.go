package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const responseProtectionErrorObject = `{"code":"upstream_error","type":"internal_error","message":"response protection is unavailable"}`

func responseProtectionFailureEvent(terminal string) string {
	failure := `{"type":"error","error":` + responseProtectionErrorObject + `}`
	if terminal == "response.failed" {
		failure = `{"type":"response.failed","response":{"id":"resp_protection","status":"failed","error":` + responseProtectionErrorObject + `}}`
	}
	return "event: " + terminal + "\ndata: " + failure + "\n\n"
}

func runResponseProtectionStream(t *testing.T, stream string, passthrough bool) (*httptest.ResponseRecorder, *gin.Context, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(stream)),
		Header: http.Header{"X-Request-Id": {"rid-protection-fixture"}}}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	var err error
	if passthrough {
		_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
	} else {
		_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
	}
	return rec, c, err
}

func opsUpstreamStatusForTest(c *gin.Context) int {
	value, ok := c.Get(OpsUpstreamStatusCodeKey)
	if !ok {
		return 0
	}
	status, _ := value.(int)
	return status
}

func opsUpstreamEventCountForTest(c *gin.Context) int {
	value, ok := c.Get(OpsUpstreamErrorsKey)
	if !ok {
		return 0
	}
	events, _ := value.([]*OpsUpstreamErrorEvent)
	return len(events)
}

func TestResponseProtectionUnavailableBeforeOutput(t *testing.T) {
	for _, terminal := range []string{"error", "response.failed"} {
		for _, passthrough := range []bool{false, true} {
			name := terminal + map[bool]string{false: "/native", true: "/passthrough"}[passthrough]
			t.Run(name, func(t *testing.T) {
				stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_protection\"}}\n\n" +
					responseProtectionFailureEvent(terminal)
				rec, c, err := runResponseProtectionStream(t, stream, passthrough)
				var retry *UpstreamFailoverError
				require.ErrorAs(t, err, &retry)
				require.True(t, retry.RetryableOnSameAccount)
				require.True(t, retry.RequestScopedTransient)
				require.Equal(t, openAIResponseProtectionSameAccountRetryMax, retry.SameAccountRetryMax)
				require.Equal(t, http.StatusServiceUnavailable, retry.StatusCode)
				require.Equal(t, http.StatusServiceUnavailable, retry.ClientStatusCode)
				require.True(t, retry.IsOpenAIRetryableServerError())
				require.False(t, retry.IsOpenAICapacityShed())
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Body.String())
				require.Equal(t, http.StatusServiceUnavailable, opsUpstreamStatusForTest(c))
			})
		}
	}
}

func TestResponseProtectionUnavailableAfterOutputIsNotReplayed(t *testing.T) {
	for _, terminal := range []string{"error", "response.failed"} {
		for _, passthrough := range []bool{false, true} {
			name := terminal + map[bool]string{false: "/native", true: "/passthrough"}[passthrough]
			t.Run(name, func(t *testing.T) {
				stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_protection\"}}\n\n" +
					"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n" +
					responseProtectionFailureEvent(terminal)
				rec, c, err := runResponseProtectionStream(t, stream, passthrough)
				require.Error(t, err)
				var retry *UpstreamFailoverError
				require.False(t, errors.As(err, &retry), "semantic output must never be replayed")
				require.Contains(t, err.Error(), "upstream response failed:")
				body := rec.Body.String()
				require.Contains(t, body, "partial answer")
				require.Contains(t, body, "response.failed")
				require.Contains(t, body, openAIResponseProtectionUnavailableMessage)
				require.Equal(t, http.StatusServiceUnavailable, opsUpstreamStatusForTest(c),
					"forwarded provider failures must be attributed upstream")
				require.Equal(t, 1, opsUpstreamEventCountForTest(c))
			})
		}
	}
}

func TestForwardedStreamValidationFailureIsRequestScoped(t *testing.T) {
	failure := `{"type":"response.failed","response":{"id":"resp_bad","status":"failed","error":{"code":"invalid_value","type":"invalid_request_error","message":"bad parameter"}}}`
	for _, passthrough := range []bool{false, true} {
		for _, prelude := range []string{"", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"} {
			name := map[bool]string{false: "native", true: "passthrough"}[passthrough]
			if prelude != "" {
				name += "/after_output"
			}
			t.Run(name, func(t *testing.T) {
				rec, c, err := runResponseProtectionStream(t, prelude+"event: response.failed\ndata: "+failure+"\n\n", passthrough)
				require.Error(t, err)
				var retry *UpstreamFailoverError
				require.False(t, errors.As(err, &retry))
				require.Contains(t, rec.Body.String(), "bad parameter")
				require.True(t, IsOpsRequestScopedError(c))
				diagnostic, ok := GetOpsStreamError(c)
				require.True(t, ok)
				require.Equal(t, http.StatusBadRequest, diagnostic.IntendedStatus)
				require.Equal(t, "invalid_value", diagnostic.Code)
				require.Equal(t, "bad parameter", diagnostic.Message)
				require.True(t, diagnostic.RequestScoped)
				require.False(t, diagnostic.CountTowardsSLA)
				require.Zero(t, opsUpstreamEventCountForTest(c))
			})
		}
	}
}

func TestNonRetryableForwardedStreamFailureIsRecordedUpstream(t *testing.T) {
	failure := `{"type":"response.failed","response":{"id":"resp_bad","status":"failed","error":{"code":"upstream_policy_block","message":"request is not allowed by upstream gateway"}}}`
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "passthrough"}[passthrough], func(t *testing.T) {
			stream := "event: response.failed\ndata: " + failure + "\n\n"
			rec, c, err := runResponseProtectionStream(t, stream, passthrough)
			require.Error(t, err)
			var retry *UpstreamFailoverError
			require.False(t, errors.As(err, &retry))
			require.Contains(t, rec.Body.String(), "not allowed by upstream gateway")
			require.False(t, IsOpsRequestScopedError(c))
			require.Equal(t, http.StatusBadGateway, opsUpstreamStatusForTest(c))
			require.Equal(t, 1, opsUpstreamEventCountForTest(c))
		})
	}
}

func TestResponseProtectionClassifierRequiresExplicitErrorMessage(t *testing.T) {
	require.True(t, isOpenAIResponseProtectionUnavailable("Response protection is unavailable.", nil))
	require.True(t, isOpenAIResponseProtectionUnavailable("", []byte(`{"error":`+responseProtectionErrorObject+`}`)))
	require.True(t, isOpenAIResponseProtectionUnavailable("", []byte("response protection is unavailable")))
	require.False(t, isOpenAIResponseProtectionUnavailable("docs say response protection is unavailable sometimes", nil))
	require.False(t, isOpenAIResponseProtectionUnavailable("",
		[]byte(`{"type":"response.output_text.delta","delta":"response protection is unavailable"}`)))
	require.False(t, openAIStreamErrorEventShouldFailover(
		[]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"quoted: response protection is unavailable"}}`),
		"quoted: response protection is unavailable"))
}

func TestResponseProtectionPhraseInOutputCompletesNormally(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "passthrough"}[passthrough], func(t *testing.T) {
			stream := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"response protection is unavailable\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"
			rec, c, err := runResponseProtectionStream(t, stream, passthrough)
			require.NoError(t, err)
			require.Contains(t, rec.Body.String(), "response.completed")
			require.Zero(t, opsUpstreamStatusForTest(c))
		})
	}
}

func TestResponseProtectionHTTPFailoverErrorIsRequestScoped(t *testing.T) {
	body := []byte(`{"error":` + responseProtectionErrorObject + `}`)
	failoverErr := newOpenAIUpstreamFailoverError(http.StatusInternalServerError, nil, body, "response protection is unavailable", false)
	require.True(t, failoverErr.RetryableOnSameAccount)
	require.True(t, failoverErr.RequestScopedTransient)
	require.Equal(t, OpenAIResponseProtectionUnavailableReason, failoverErr.Reason)
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.ClientStatusCode)
}
