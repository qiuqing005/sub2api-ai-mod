package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	claudeRequestGzipThreshold = 30_000_000
	claudeRequestWireLimit     = 31_000_000
	claudeRequestGzipExtraKey  = "claude_request_gzip_enabled"
)

var errClaudeCompressedBodyLimit = errors.New("Claude compressed request exceeds wire limit")

// ClaudeRequestSizeError is terminal for the request, not an account failure.
// Measurements never include request contents or credentials.
type ClaudeRequestSizeError struct {
	Kind             string
	RawBytes         int64
	WireBytesAtLeast int64
	TextBytesAtLeast int64
	LimitBytes       int64
	UpstreamStatus   int
	Cached           bool
}

func (e *ClaudeRequestSizeError) Error() string {
	if e.Cached {
		return "This unchanged Claude request was already rejected for its body/text/context size. It was not sent upstream again. Shorten the conversation or tool results before retrying; no previous task was replayed."
	}
	if e.UpstreamStatus != 0 {
		reason := "request body size limit"
		if e.Kind == "text_bytes" || e.Kind == "context" {
			reason = "decoded text or context limit (gzip does not reduce decoded content)"
		}
		return fmt.Sprintf("Claude upstream rejected this request (HTTP %d): %s. Compact conversation history or shorten tool results/attachments before retrying. The gateway will not retry this size error or replay a previous turn.", e.UpstreamStatus, reason)
	}
	if e.Kind == "text_bytes" {
		return fmt.Sprintf("Claude request contains at least %d decoded text bytes, exceeding the %d-byte upstream text limit. Gzip cannot reduce decoded text. Compact conversation history or shorten tool results, then retry. This oversized attempt was not sent upstream.", e.TextBytesAtLeast, e.LimitBytes)
	}
	return fmt.Sprintf("Claude request gzip output is at least %d bytes, exceeding the %d-byte compressed request limit (uncompressed request: %d bytes). Compression stopped at the limit; the exact compressed size was not measured. Compact conversation history or reduce attachments, then retry. This oversized attempt was not sent upstream.", e.WireBytesAtLeast, e.LimitBytes, e.RawBytes)
}

func (e *ClaudeRequestSizeError) ClientCode() string {
	if e.Kind == "text_bytes" || e.Kind == "context" {
		return "context_length_exceeded"
	}
	return "request_too_large"
}

func (e *ClaudeRequestSizeError) HTTPStatus() int {
	if e.ClientCode() == "context_length_exceeded" {
		return http.StatusBadRequest
	}
	return http.StatusRequestEntityTooLarge
}

// Run only after all JSON transformations and header overrides. The caller keeps
// the original JSON for usage hashes, diagnostics, and model-option inspection.
func applyClaudeRequestCompression(c *gin.Context, account *Account, req *http.Request, body []byte) error {
	if len(body) <= claudeRequestGzipThreshold || !extensionEnabled(extClaudeGzip) || account == nil || req == nil || req.URL == nil ||
		account.Platform != PlatformAnthropic || account.Type == AccountTypeServiceAccount ||
		req.Method != http.MethodPost || !strings.HasSuffix(strings.TrimRight(req.URL.Path, "/"), "/v1/messages") ||
		!strings.HasPrefix(gjson.GetBytes(body, "model").String(), "claude-") {
		return nil
	}
	port := req.URL.Port()
	official := req.URL.Scheme == "https" && strings.EqualFold(req.URL.Hostname(), "api.anthropic.com") &&
		(port == "" || port == "443") && req.URL.User == nil
	enabled := official
	if configured, exists := account.Extra[claudeRequestGzipExtraKey]; exists {
		// An invalid explicit setting fails closed, never silently enabling gzip.
		enabled = false
		switch value := configured.(type) {
		case bool:
			enabled = value
		case string:
			enabled, _ = strconv.ParseBool(strings.TrimSpace(value))
		}
	}
	if !enabled {
		return nil
	}
	ctx := req.Context()
	if c != nil && c.Request != nil {
		if err := c.Request.Context().Err(); err != nil {
			return err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(c.Request.Context(), cancel)
		defer stop()
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Local admission uses compressed bytes only. Decoded-text/context limits
	// are classified from an actual upstream response, never guessed here.
	wire, err := gzipClaudeRequestBody(ctx, body, claudeRequestWireLimit)
	if errors.Is(err, errClaudeCompressedBodyLimit) {
		return &ClaudeRequestSizeError{Kind: "wire_bytes", RawBytes: int64(len(body)),
			WireBytesAtLeast: claudeRequestWireLimit + 1, LimitBytes: claudeRequestWireLimit}
	}
	if err != nil {
		return err
	}
	if req.Body != nil {
		_ = req.Body.Close()
	}
	req.Body = io.NopCloser(bytes.NewReader(wire))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(wire)), nil }
	req.ContentLength = int64(len(wire))
	req.TransferEncoding = nil
	for key := range req.Header {
		switch strings.ToLower(key) {
		case "content-length", "transfer-encoding", "content-encoding":
			delete(req.Header, key)
		}
	}
	req.Header.Set("Content-Encoding", "gzip")
	return nil
}

type claudeGzipBuffer struct {
	bytes.Buffer
	limit int
}

func (b *claudeGzipBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.Len()
	if len(p) > remaining {
		n, _ := b.Buffer.Write(p[:remaining])
		return n, errClaudeCompressedBodyLimit
	}
	return b.Buffer.Write(p)
}

func gzipClaudeRequestBody(ctx context.Context, body []byte, limit int) ([]byte, error) {
	buffer := &claudeGzipBuffer{limit: limit}
	// Fast matching can miss the reduced alphabet of high-entropy base64.
	// Only a size failure gets one entropy-only retry; reuse bounded storage.
	for _, level := range []int{gzip.BestSpeed, gzip.HuffmanOnly} {
		buffer.Reset()
		err := writeClaudeRequestGzip(ctx, body, buffer, level)
		if err == nil {
			return buffer.Bytes(), nil
		}
		if !errors.Is(err, errClaudeCompressedBodyLimit) {
			return nil, err
		}
	}
	return nil, errClaudeCompressedBodyLimit
}

// Keep only the encoders. The returned bytes are still owned by req.GetBody
// and must not be recycled before the last retry finishes.
var claudeFastWriters, claudeHuffmanWriters sync.Pool

func writeClaudeRequestGzip(ctx context.Context, body []byte, buffer *claudeGzipBuffer, level int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var pool *sync.Pool
	switch level {
	case gzip.BestSpeed:
		pool = &claudeFastWriters
	case gzip.HuffmanOnly:
		pool = &claudeHuffmanWriters
	default:
		return fmt.Errorf("unsupported Claude gzip level: %d", level)
	}
	writer, _ := pool.Get().(*gzip.Writer)
	if writer == nil {
		var err error
		writer, err = gzip.NewWriterLevel(buffer, level)
		if err != nil {
			return err
		}
	} else {
		writer.Reset(buffer)
	}
	defer func() {
		writer.Reset(io.Discard)
		pool.Put(writer)
	}()
	for offset := 0; offset < len(body); {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(offset+64*1024, len(body))
		if _, err := writer.Write(body[offset:end]); err != nil {
			return err
		}
		offset = end
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return ctx.Err()
}
