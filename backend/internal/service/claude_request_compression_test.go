package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func claudeCompressionTestBody(size int) []byte {
	prefix := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"`)
	suffix := []byte(`"}],"stream":true}`)
	body := make([]byte, size)
	copy(body, prefix)
	for i := len(prefix); i < size-len(suffix); i++ {
		body[i] = 'A'
	}
	copy(body[size-len(suffix):], suffix)
	return body
}

func TestClaudeRequestCompressionGzipBoundedAndCanceled(t *testing.T) {
	body := make([]byte, 4096)
	_, err := rand.New(rand.NewSource(7)).Read(body)
	require.NoError(t, err)
	wire, err := gzipClaudeRequestBody(context.Background(), body, len(body)*2)
	require.NoError(t, err)
	exact, err := gzipClaudeRequestBody(context.Background(), body, len(wire))
	require.NoError(t, err)
	require.Equal(t, wire, exact, "the exact wire limit must remain allowed")
	tooLarge, err := gzipClaudeRequestBody(context.Background(), body, len(wire)-1)
	require.ErrorIs(t, err, errClaudeCompressedBodyLimit)
	require.Nil(t, tooLarge, "never send a truncated gzip stream")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wire, err = gzipClaudeRequestBody(ctx, body, 100_000)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, wire)
}

func TestClaudeRequestCompressionScope(t *testing.T) {
	body := claudeCompressionTestBody(claudeRequestGzipThreshold + 1)
	for _, tc := range []struct {
		name, target, platform, accountType string
		extra                               map[string]any
		wantGzip                            bool
	}{
		{name: "official", target: claudeAPIURL, platform: PlatformAnthropic, accountType: AccountTypeOAuth, wantGzip: true},
		{name: "explicit rollback", target: claudeAPIURL, platform: PlatformAnthropic, extra: map[string]any{claudeRequestGzipExtraKey: false}},
		{name: "string rollback", target: claudeAPIURL, platform: PlatformAnthropic, extra: map[string]any{claudeRequestGzipExtraKey: "false"}},
		{name: "invalid setting", target: claudeAPIURL, platform: PlatformAnthropic, extra: map[string]any{claudeRequestGzipExtraKey: "invalid"}},
		{name: "unverified relay", target: "https://relay.example/v1/messages", platform: PlatformAnthropic},
		{name: "relay opt in", target: "https://relay.example/v1/messages", platform: PlatformAnthropic, extra: map[string]any{claudeRequestGzipExtraKey: true}, wantGzip: true},
		{name: "other platform", target: claudeAPIURL, platform: PlatformOpenAI},
		{name: "count tokens", target: "https://api.anthropic.com/v1/messages/count_tokens", platform: PlatformAnthropic},
		{name: "vertex", target: claudeAPIURL, platform: PlatformAnthropic, accountType: AccountTypeServiceAccount},
		{name: "suffix host", target: "https://api.anthropic.com.example/v1/messages", platform: PlatformAnthropic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, tc.target, bytes.NewReader(body))
			require.NoError(t, err)
			account := &Account{Platform: tc.platform, Type: tc.accountType, Extra: tc.extra}
			require.NoError(t, applyClaudeRequestCompression(nil, account, req, body))
			require.Equal(t, tc.wantGzip, getHeaderRaw(req.Header, "Content-Encoding") == "gzip")
			if !tc.wantGzip {
				require.Equal(t, int64(len(body)), req.ContentLength)
			}
		})
	}
}

func TestClaudeRequestCompressionAcceptsLargeDecodedText(t *testing.T) {
	body := claudeCompressionTestBody(40_000_000)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, claudeAPIURL, bytes.NewReader(body))
	require.NoError(t, err)
	account := &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	require.NoError(t, applyClaudeRequestCompression(nil, account, req, body))
	require.Equal(t, "gzip", getHeaderRaw(req.Header, "Content-Encoding"))
	require.LessOrEqual(t, req.ContentLength, int64(claudeRequestWireLimit))
	reader, err := gzip.NewReader(req.Body)
	require.NoError(t, err)
	decoded, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.NoError(t, req.Body.Close())
	require.True(t, bytes.Equal(body, decoded), "gzip must not truncate decoded text")
}

func TestClaudeRequestCompressionOverridesFramingOnly(t *testing.T) {
	body := claudeCompressionTestBody(claudeRequestGzipThreshold + 1)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, claudeAPIURL, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header["content-length"] = []string{"999"}
	req.Header["Content-Length"] = []string{"888"}
	req.Header["content-encoding"] = []string{"zstd"}
	req.Header["Content-Encoding"] = []string{"br"}
	req.Header["Transfer-Encoding"] = []string{"chunked"}
	req.Header.Set("Accept-Encoding", "identity")
	req.TransferEncoding = []string{"chunked"}
	require.NoError(t, applyClaudeRequestCompression(nil, &Account{Platform: PlatformAnthropic}, req, body))
	require.Empty(t, getHeaderRaw(req.Header, "Content-Length"))
	require.Empty(t, getHeaderRaw(req.Header, "Transfer-Encoding"))
	require.Empty(t, req.TransferEncoding)
	require.Equal(t, "identity", req.Header.Get("Accept-Encoding"))
	encodings := 0
	for key, values := range req.Header {
		if strings.EqualFold(key, "Content-Encoding") {
			encodings++
			require.Equal(t, []string{"gzip"}, values)
		}
	}
	require.Equal(t, 1, encodings)
}

func TestClaudeRequestCompressionWireLimitOnAttachment(t *testing.T) {
	// Local-only invalid-image fixture. It must never reach an HTTP transport.
	random := make([]byte, 32*1024*1024)
	_, err := rand.New(rand.NewSource(11)).Read(random)
	require.NoError(t, err)
	var body bytes.Buffer
	body.WriteString(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`)
	encoder := base64.NewEncoder(base64.StdEncoding, &body)
	_, err = encoder.Write(random)
	require.NoError(t, err)
	require.NoError(t, encoder.Close())
	body.WriteString(`"}}]}]}`)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, claudeAPIURL, bytes.NewReader(body.Bytes()))
	require.NoError(t, err)
	err = applyClaudeRequestCompression(nil, &Account{Platform: PlatformAnthropic}, req, body.Bytes())
	var sizeErr *ClaudeRequestSizeError
	require.ErrorAs(t, err, &sizeErr)
	require.Equal(t, "wire_bytes", sizeErr.Kind)
	require.Equal(t, int64(31_000_000), sizeErr.LimitBytes)
	require.Equal(t, int64(31_000_001), sizeErr.WireBytesAtLeast)
	require.Equal(t, int64(body.Len()), sizeErr.RawBytes)
	require.Empty(t, getHeaderRaw(req.Header, "Content-Encoding"), "a partial compressed body must not replace the original request")
}

func TestClaudeRequestCompressionHonorsBothContexts(t *testing.T) {
	body := claudeCompressionTestBody(claudeRequestGzipThreshold + 1)
	for _, cancelClient := range []bool{true, false} {
		clientCtx, cancelClientCtx := context.WithCancel(context.Background())
		upstreamCtx, cancelUpstreamCtx := context.WithCancel(context.Background())
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(clientCtx)
		req, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, claudeAPIURL, bytes.NewReader(body))
		require.NoError(t, err)
		if cancelClient {
			cancelClientCtx()
		} else {
			cancelUpstreamCtx()
		}
		err = applyClaudeRequestCompression(c, &Account{Platform: PlatformAnthropic}, req, body)
		cancelClientCtx()
		cancelUpstreamCtx()
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, getHeaderRaw(req.Header, "Content-Encoding"))
	}
}

func TestClaudeRequestCompressionBuilderBoundary(t *testing.T) {
	for _, size := range []int{30_000_000, 30_000_001} {
		body := claudeCompressionTestBody(size)
		for _, passthrough := range []bool{false, true} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request.Header.Set("Accept-Encoding", "identity")
			svc := &GatewayService{cfg: &config.Config{}}
			account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
			var req *http.Request
			var plain []byte
			var err error
			if passthrough {
				req, plain, err = svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "test-key")
			} else {
				req, plain, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "test-key", "apikey", "claude-opus-5-5", true, false)
			}
			require.NoError(t, err)
			require.Equal(t, body, plain, "diagnostics and billing must retain decoded JSON")
			wire, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.NoError(t, req.Body.Close())
			require.Equal(t, int64(len(wire)), req.ContentLength)
			require.Equal(t, "identity", getHeaderRaw(req.Header, "Accept-Encoding"), "request compression must not change response encoding")
			if size == 30_000_000 {
				require.Empty(t, getHeaderRaw(req.Header, "Content-Encoding"))
				require.Equal(t, body, wire)
				continue
			}
			require.Equal(t, "gzip", getHeaderRaw(req.Header, "Content-Encoding"))
			require.Less(t, len(wire), 31_000_000)
			reader, err := gzip.NewReader(bytes.NewReader(wire))
			require.NoError(t, err)
			decoded, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, reader.Close())
			require.Equal(t, body, decoded)
			require.NotNil(t, req.GetBody)
			replay, err := req.GetBody()
			require.NoError(t, err)
			replayWire, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.NoError(t, replay.Close())
			require.Equal(t, wire, replayWire)
		}
	}
}

func BenchmarkClaudeRequestGzip31MB(b *testing.B) {
	body := claudeCompressionTestBody(31_000_000)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := gzipClaudeRequestBody(context.Background(), body, claudeRequestWireLimit); err != nil {
			b.Fatal(err)
		}
	}
}
