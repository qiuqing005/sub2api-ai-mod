package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDeepSeekChatSizeByResolvedPlatform(t *testing.T) {
	for _, endpoint := range []string{EndpointResponses, EndpointChatCompletions, EndpointMessages, "/v1/tools/ocr"} {
		for _, route := range []struct{ group, target string }{
			{service.PlatformDeepseek, ""}, {service.PlatformOpenAI, service.PlatformDeepseek},
			{service.PlatformDeepseek, service.PlatformOpenAI}, {service.PlatformDeepseek, service.PlatformAnthropic},
		} {
			for _, size := range []int64{48 << 20, 48<<20 + 1} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, endpoint, nil)
				if route.target != "" {
					c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), route.target))
				}
				key := &service.APIKey{Group: &service.Group{Platform: route.group}}
				want := size > 48<<20 && endpoint != "/v1/tools/ocr" && (route.target == service.PlatformDeepseek || (route.target == "" && route.group == service.PlatformDeepseek))
				require.Equal(t, want, (&OpenAIGatewayHandler{}).rejectDeepSeekChatSize(c, key, size, endpoint == EndpointMessages))
				if want {
					require.Equal(t, 413, rec.Code)
					require.Contains(t, rec.Body.String(), "invalid_request_error")
				} else {
					require.False(t, c.Writer.Written())
				}
			}
		}
	}
}
