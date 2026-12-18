package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

// codexRequestContentEncoding is the encoding the official Codex client uses
// for Responses request bodies sent to the ChatGPT Codex backend.
const codexRequestContentEncoding = "zstd"

// codexRequestZstdEncoder is shared by all requests. EncodeAll is safe for
// concurrent use; SpeedDefault corresponds to zstd level 3, the level used by
// the official Codex client.
var codexRequestZstdEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
})

var codexFastZstdEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	// Pin the ordinary encoder's window before choosing its faster matcher.
	return zstd.NewWriter(nil, zstd.WithWindowSize(segmentZstdWindow), zstd.WithEncoderLevel(zstd.SpeedFastest))
})

// codexResponsesEndpoint is the parsed form of chatgptCodexURL.
var codexResponsesEndpoint = sync.OnceValue(func() *url.URL {
	parsed, err := url.Parse(chatgptCodexURL)
	if err != nil {
		panic(fmt.Sprintf("invalid chatgptCodexURL %q: %v", chatgptCodexURL, err))
	}
	return parsed
})

// isCodexResponsesUpstreamRequest reports whether req targets the ChatGPT Codex
// Responses endpoint itself. Sub-paths such as /compact are left unchanged.
func isCodexResponsesUpstreamRequest(req *http.Request) bool {
	if req == nil || req.URL == nil || req.Method != http.MethodPost {
		return false
	}
	endpoint := codexResponsesEndpoint()
	return strings.EqualFold(req.URL.Scheme, endpoint.Scheme) &&
		strings.EqualFold(req.URL.Host, endpoint.Host) &&
		strings.TrimSuffix(req.URL.Path, "/") == endpoint.Path
}

// applyCodexRequestCompression compresses the final body of an upstream request
// to the ChatGPT Codex Responses endpoint with zstd when the account enables it,
// as the official Codex client does when signed in with ChatGPT. It must run
// after every step that reads or rewrites the request body. Requests that
// already carry a Content-Encoding, have no body, or target other endpoints are
// left unchanged.
func applyCodexRequestCompression(req *http.Request, account *Account) error {
	return applyObservedCodexCompression(req, account, nil)
}

func applyObservedCodexCompression(req *http.Request, account *Account, observer *gin.Context) error {
	if req == nil || account == nil || !account.IsOpenAIOAuthLike() {
		return nil
	}
	// The device profile has already counted its frame in the body builder.
	if strings.TrimSpace(req.Header.Get("Content-Encoding")) != "" {
		return nil
	}
	size := req.ContentLength
	b := codexBucket(size)
	switch {
	case !isCodexResponsesUpstreamRequest(req):
		b.record(&b.Compression, codexIneligible, "endpoint", 0, 0, 0)
		return nil
	case !extensionEnabled(extCodexZstd) || !account.IsCodexRequestCompressionEnabled():
		b.record(&b.Compression, codexDisabled, "disabled", 0, 0, 0)
		return nil
	case req.GetBody == nil:
		b.record(&b.Compression, codexIneligible, "one_shot", 0, 0, 0)
		return nil
	}

	defer BeginUsageStage(observer, "compress")()
	start := time.Now()
	var body []byte
	var segments *segmentedOpenAIBody
	upload, _ := req.Body.(*openAIStreamUpload)
	if upload != nil {
		body, segments = upload.data, upload.segments
	} else {
		bodyReader, err := req.GetBody()
		if err != nil {
			b.record(&b.Compression, codexFailure, "read", time.Since(start), 0, 0)
			return fmt.Errorf("read codex request body for compression: %w", err)
		}
		body, err = io.ReadAll(bodyReader)
		_ = bodyReader.Close()
		if err != nil {
			b.record(&b.Compression, codexFailure, "read", time.Since(start), 0, 0)
			return fmt.Errorf("read codex request body for compression: %w", err)
		}
	}
	size = int64(len(body))
	if segments != nil {
		size = segments.size()
	}
	b = codexBucket(size)
	if size == 0 {
		b.record(&b.Compression, codexIneligible, "empty", time.Since(start), 0, 0)
		return nil
	}
	ctx := req.Context()
	policy := codexPolicyFor(size, false)
	options := codexFrameOptions{segmented: segments != nil, fast: policy.fast, compact: policy.compact}
	retry := codexFrameFor(ctx, policy)
	frame, reused := retry.take(ctx, account.ID, size, options, body, segments)
	outcome := codexHit
	if reused {
		outcome = codexReused
	} else if segments != nil {
		var err error
		frame.blocks, err = segments.encodeZstdPolicy(ctx, policy)
		if err != nil {
			segments.encodeFallback = true
			if ctx.Err() != nil {
				b.record(&b.Compression, codexFailure, "canceled", time.Since(start), 0, 0)
				return ctx.Err()
			}
			body = segments.bytes()
		}
	}
	if !reused && frame.blocks == nil {
		getEncoder := codexRequestZstdEncoder
		if policy.fast {
			getEncoder = codexFastZstdEncoder
		}
		encoder, err := getEncoder()
		if err != nil {
			b.record(&b.Compression, codexFailure, "encoder", time.Since(start), 0, 0)
			return fmt.Errorf("create zstd encoder: %w", err)
		}
		frame.wire = encoder.EncodeAll(body, make([]byte, 0, len(body)/4))
	}
	if err := ctx.Err(); err != nil {
		b.record(&b.Compression, codexFailure, "canceled", time.Since(start), 0, 0)
		return err
	}
	if !reused && (segments == nil || frame.blocks != nil) {
		retry.remember(account.ID, size, options, frame)
	}
	b.record(&b.Compression, outcome, "", time.Since(start), size, size-frame.size())

	if req.Body != nil {
		_ = req.Body.Close()
	}
	req.ContentLength = frame.size()
	compressed := frame.wire
	if frame.blocks != nil {
		wire := &openAIStreamUpload{segments: frame.blocks, reader: frame.blocks.reader()}
		req.Body, req.GetBody = wire, wire.replay
	} else if upload != nil {
		bindOpenAIStreamUpload(req, compressed)
	} else {
		req.Body = io.NopCloser(bytes.NewReader(compressed))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(compressed)), nil
		}
	}
	req.TransferEncoding = nil
	req.Header.Del("Transfer-Encoding")
	req.Header.Del("Content-Length")
	req.Header.Set("Content-Encoding", codexRequestContentEncoding)
	return nil
}
