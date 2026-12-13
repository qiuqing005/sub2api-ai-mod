package service

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPTImage26ForcedBridgeNeverCallsAnotherModel(t *testing.T) {
	for _, model := range []string{"gpt-image-2.6-flare", "gpt-image-2.6-sunburst"} {
		for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
			t.Run(model+"/"+accountType, func(t *testing.T) {
				body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw"}`, model))
				c, rec := newOpenAIImagesTestContext(t, body)
				upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
				svc := newOpenAIImagesTestService(upstream)
				parsed, err := svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, err)
				account := directImagesTestAccount()
				account.Type = accountType
				result, err := svc.ForwardImages(withOpenAIImagesForceResponses(context.Background()), c, account, body, parsed, "")
				require.ErrorContains(t, err, "native Images endpoint")
				require.Nil(t, result)
				require.Empty(t, upstream.requests)
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Equal(t, "model_not_supported", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				_, err = buildOpenAIImagesResponsesRequest(parsed, model)
				require.ErrorContains(t, err, "native Images endpoint")
			})
		}
	}
}

func TestGPTImage26APIKeyPreservesNativeOptions(t *testing.T) {
	for _, model := range []string{"gpt-image-2.6-flare", "gpt-image-2.6-sunburst"} {
		for _, options := range []string{
			`"output_format":"gif","frame_count":2,"frame_duration_ms":100`,
			`"output_format":"svg","svg":{"model":"gpt-6-astra","reasoning":{"effort":"high"}}`,
		} {
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw","complexity":"low",%s}`, model, options))
			c, _ := newOpenAIImagesTestContext(t, body)
			upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(context.Background(), c, newOpenAIImagesAPIKeyAccount(), body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, model, result.UpstreamModel)
			require.JSONEq(t, string(body), string(upstream.lastBody))
		}
	}
}
