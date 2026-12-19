//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSegmentedMemoryMaterializationBudget(t *testing.T) {
	if !segmentCodecAvailable {
		t.Skip("requires jsonv2")
	}
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extSegmentedJSON: "true"})
	base := bytes.Replace(segmentedTextFixture(segmentMinBytes), []byte("gpt-5.1"), []byte("gpt-6.2-sol"), 1)
	for _, sep := range []string{`\u2028`, "\u2029"} {
		t.Run(strconv.Quote(sep), func(t *testing.T) {
			raw := bytes.Replace(base, []byte("aaaa"), []byte(sep), 1)
			up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
				responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
			}}
			budget := httputil.NewBodyMemoryBudget(int64(len(raw) + 1))
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			defer release()
			c, rec, _, svc := newOpenAIResetRetryForward(t, up, ctx)
			_, err := svc.Forward(ctx, c, newOpenAIResetRetryAccount(), raw)
			_, used := budget.Snapshot()
			t.Logf("budget=%d attempts=%d used=%d err=%v", len(raw)+1, len(up.requests), used, err)
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Empty(t, up.requests)
			require.Zero(t, rec.Body.Len())
			require.Zero(t, used)

			budget.SetLimit(int64(len(raw) * 4))
			ctx, releaseOK := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			defer releaseOK()
			c, _, _, svc = newOpenAIResetRetryForward(t, up, ctx)
			_, err = svc.Forward(ctx, c, newOpenAIResetRetryAccount(), raw)
			require.NoError(t, err)
			require.Equal(t, []bool{false}, up.segmented)
			require.Greater(t, len(up.bodies[0]), len(raw)+1)
			require.Equal(t, "developer", gjson.GetBytes(up.bodies[0], "input.0.role").String())
			require.True(t, gjson.GetBytes(raw, "input.2.content").String() == gjson.GetBytes(up.bodies[0], "input.3.content").String())
			_, used = budget.Snapshot()
			require.Zero(t, used)
		})
	}
}

type compactMemoryBody struct {
	io.Reader
	closes int
}

func (b *compactMemoryBody) Close() error {
	b.closes++
	return nil
}

type compactMemoryUpstream struct {
	httpUpstreamRecorder
	first         *compactMemoryBody
	closesAtRetry int
}

func (u *compactMemoryUpstream) Do(req *http.Request, proxy string, id int64, n int) (*http.Response, error) {
	if len(u.requests) == 1 {
		u.closesAtRetry = u.first.closes
	}
	return u.httpUpstreamRecorder.Do(req, proxy, id, n)
}

func (u *compactMemoryUpstream) DoWithTLS(req *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, n)
}

func TestCompactMemoryClosesSSEBeforeRetry(t *testing.T) {
	const failed = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"context window exceeded"}}}` + "\n\n"
	for _, stream := range []string{"true", "false"} {
		t.Run("stream="+stream, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.5","stream":` + stream + `,"instructions":"compact-test","input":[{"type":"message","role":"user","content":"hello"},{"type":"compaction_trigger"}]}`)
			up := &compactMemoryUpstream{first: &compactMemoryBody{Reader: strings.NewReader(failed)}}
			last := &compactMemoryBody{Reader: strings.NewReader(openAIResetRetryCompletedStream)}
			up.responses = []*http.Response{openAIResetRetryStreamResponse("first", up.first), openAIResetRetryStreamResponse("last", last)}
			c, rec, _, svc := newOpenAIResetRetryForward(t, up, nil)
			c.Request.Body = io.NopCloser(bytes.NewReader(body))
			MarkOpenAINativeCompactionV2(c)
			svc.cfg.Gateway.OpenAICompactModel = "gpt-5.4"
			account, _ := compactFallbackManagedProxyAccount()
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Len(t, up.requests, 2)
			require.Equal(t, 1, up.closesAtRetry)
			require.Equal(t, 1, up.first.closes)
			require.Equal(t, 1, last.closes)
			require.Equal(t, "gpt-5.4", result.UpstreamModel)
			require.True(t, HasCompactionTriggerInInput(up.bodies[1]))
			require.NotContains(t, rec.Body.String(), "context_length_exceeded")
			require.Contains(t, rec.Body.String(), "recovered")
		})
	}
}
