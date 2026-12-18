package httputil

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	requestBodyReadInitCap    = 512
	requestBodyReadMaxInitCap = 1 << 20
	jsonUTF8BOMLen            = 3
	// Fallback for callers without an explicit ingress limit. Gateway requests
	// use their configured limit instead, with bounded decompression in both cases.
	maxDecompressedBodySize  = 64 << 20
	maxRequestZstdWindowSize = 8 << 20
)

// PrereadBody 回填已读取完成的请求体：作为 io.ReadCloser 可被再次顺序消费
// （multipart 流式解析），同时暴露 Bytes() 让 ReadRequestBodyWithPrealloc
// 直接返回原始切片，避免二次分配与复制。
//
// 注意：ReadRequestBodyWithPrealloc 对 PrereadBody 的快速路径不检查内部
// reader 是否已被（部分）消费——包装的字节完整且不可变，即使 reader 已被
// 流式消费过，Bytes() 也始终返回完整请求体。
type PrereadBody struct {
	body         []byte
	reader       *bytes.Reader
	readStarted  time.Time
	readElapsed  time.Duration
	readMeasured bool
	// wire 是本包首读时记下的线上原文（解压前），wireEncoding 是它的 Content-Encoding。
	// 原样中继靠它按原字节出站；请求体被改成别的内容后就不再可得（见 NewPrereadBodyFrom）。
	wire         []byte
	wireEncoding string
}

// NewPrereadBody 包装一段已读取的请求体。
func NewPrereadBody(body []byte) *PrereadBody {
	return &PrereadBody{body: body, reader: bytes.NewReader(body)}
}

// Read 实现 io.Reader（转发给内部 bytes.Reader）。
func (p *PrereadBody) Read(b []byte) (int, error) {
	if p == nil {
		return 0, io.EOF
	}
	return p.reader.Read(b)
}

// Close 实现 io.Closer；请求体已在内存中，无需释放资源。
func (p *PrereadBody) Close() error { return nil }

// Bytes 返回完整的原始请求体切片。
func (p *PrereadBody) Bytes() []byte {
	if p == nil {
		return nil
	}
	return p.body
}

// ForgetCommittedBody drops all ingress aliases, including compressed wire
// bytes, while retaining upload timing for middleware. Only the handler may
// call this after all relay and replay paths have become ineligible.
func ForgetCommittedBody(req *http.Request) {
	if req == nil {
		return
	}
	if p, ok := req.Body.(*PrereadBody); ok && p != nil {
		p.body, p.wire, p.wireEncoding = nil, nil, ""
		if p.reader != nil {
			p.reader.Reset(nil)
		}
	}
}

// Retain the original ReadCloser on failure; replacing it with a PrereadBody
// would present an incomplete upload as a successfully read, empty request.
type failedUploadBody struct {
	io.ReadCloser
	started time.Time
	elapsed time.Duration
}

// RequestBodyInterval keeps the first wire read separate from decompression and middleware rereads.
func RequestBodyInterval(req *http.Request) (time.Time, time.Time) {
	if req != nil {
		switch b := req.Body.(type) {
		case *failedUploadBody:
			return b.started, b.started.Add(b.elapsed)
		case *PrereadBody:
			if b != nil && b.readMeasured {
				return b.readStarted, b.readStarted.Add(b.readElapsed)
			}
		}
	}
	return time.Time{}, time.Time{}
}

// RequestBodyReadMillis reports the observed first read, excluding decoding and rereads.
func RequestBodyReadMillis(req *http.Request) *int64 {
	if req == nil {
		return nil
	}
	if failed, ok := req.Body.(*failedUploadBody); ok {
		ms := failed.elapsed.Milliseconds()
		return &ms
	}
	p, ok := req.Body.(*PrereadBody)
	if !ok || p == nil || !p.readMeasured {
		return nil
	}
	ms := p.readElapsed.Milliseconds()
	return &ms
}

// Wire 返回请求在线上的原始字节与 Content-Encoding；ok=false 表示原文已不可得。
func (p *PrereadBody) Wire() (wire []byte, encoding string, ok bool) {
	if p == nil || p.wire == nil {
		return nil, "", false
	}
	return p.wire, p.wireEncoding, true
}

// NewPrereadBodyFrom 回填请求体；内容与 prev 相同时沿用 prev 记下的线上原文。
func NewPrereadBodyFrom(prev io.Reader, body []byte) *PrereadBody {
	next := NewPrereadBody(body)
	if p, ok := prev.(*PrereadBody); ok && p != nil {
		next.readStarted, next.readElapsed, next.readMeasured = p.readStarted, p.readElapsed, p.readMeasured
		if p.wire != nil && bytes.Equal(p.body, body) {
			next.wire, next.wireEncoding = p.wire, p.wireEncoding
		}
	}
	return next
}

// ReadRequestBodyWithPrealloc reads request body with preallocated buffer based
// on content length, transparently decoding any Content-Encoding the upstream
// client used to compress the body (zstd, gzip, deflate).
// 已由 PrereadBody 回填的请求体直接返回其完整切片（零拷贝），不检查内部
// reader 是否已被消费——见 PrereadBody 的文档说明。
func ReadRequestBodyWithPrealloc(req *http.Request) ([]byte, error) {
	body, err := readRequestBodyWithBudget(req, 0)
	if err == nil && req != nil {
		body.publish(req)
		observeRequestBody(req, body.data)
	}
	return body.data, err
}

// requestBodyBuffer carries only allocations owned by the current helper.
// Borrowed input (notably PrereadBody) has no charge to release: its original
// owner may still retain it even if normalization creates a replacement.
type requestBodyBuffer struct {
	data         []byte
	readStarted  time.Time
	readElapsed  time.Duration
	readMeasured bool
	charged      int64
	wire         []byte
	wireCharged  int64
	wireEncoding string
	borrowed     bool
}

func (b *requestBodyBuffer) release(ctx context.Context) {
	charged := b.charged + b.wireCharged
	*b = requestBodyBuffer{}
	releaseRequestBodyMemory(ctx, charged)
}

func (b requestBodyBuffer) publish(req *http.Request) {
	if !b.borrowed {
		req.Body = &PrereadBody{body: b.data, reader: bytes.NewReader(b.data), wire: b.wire, wireEncoding: b.wireEncoding, readStarted: b.readStarted, readElapsed: b.readElapsed, readMeasured: b.readMeasured}
	}
}

func readRequestBodyWithBudget(req *http.Request, maxDecodedBytes int64) (requestBodyBuffer, error) {
	if req == nil || req.Body == nil {
		return requestBodyBuffer{}, nil
	}
	if err := req.Context().Err(); err != nil {
		return requestBodyBuffer{}, err
	}
	maxDecodedBytes = decodedRequestBodyLimit(req, maxDecodedBytes)
	if preread, ok := req.Body.(*PrereadBody); ok {
		if maxDecodedBytes > 0 && int64(len(preread.Bytes())) > maxDecodedBytes {
			return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxDecodedBytes}
		}
		return requestBodyBuffer{data: preread.Bytes(), borrowed: true, readStarted: preread.readStarted, readElapsed: preread.readElapsed, readMeasured: preread.readMeasured}, nil
	}

	capHint := requestBodyReadInitCap
	if req.ContentLength > 0 {
		switch {
		case req.ContentLength < int64(requestBodyReadInitCap):
			capHint = requestBodyReadInitCap
		case req.ContentLength > int64(requestBodyReadMaxInitCap):
			capHint = requestBodyReadMaxInitCap
		default:
			capHint = int(req.ContentLength)
		}
	}

	enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
	reader := req.Body
	lengthHint := req.ContentLength
	if maxDecodedBytes > 0 && (enc == "" || enc == "identity") {
		reader = http.MaxBytesReader(nil, reader, maxDecodedBytes)
		if lengthHint > maxDecodedBytes {
			lengthHint = -1
		}
	}
	startedAt := time.Now()
	raw, err := readRequestBodyChunksWithBudget(req.Context(), reader, capHint, lengthHint)
	if err != nil {
		elapsed := time.Since(startedAt)
		var readErr *RequestBodyReadError
		if errors.As(err, &readErr) {
			readErr.Elapsed = elapsed
		}
		if _, recorded := req.Body.(*failedUploadBody); !recorded {
			req.Body = &failedUploadBody{ReadCloser: req.Body, started: startedAt, elapsed: elapsed}
		}
		return requestBodyBuffer{}, err
	}

	raw.readStarted, raw.readElapsed, raw.readMeasured = startedAt, time.Since(startedAt), true
	// 读完即回填成 PrereadBody：后续读取零拷贝拿到解码后的内容，同时留住线上原文。
	if enc == "" || enc == "identity" {
		raw.wire = raw.data
		return raw, nil
	}

	decoded, err := decompressRequestBodyWithBudget(req.Context(), enc, raw.data, maxDecodedBytes)
	if err != nil {
		req.Body = &failedUploadBody{ReadCloser: req.Body, started: startedAt, elapsed: raw.readElapsed}
		raw.release(req.Context())
		return requestBodyBuffer{}, fmt.Errorf("decode Content-Encoding %q: %w", enc, err)
	}
	// Raw relay keeps the compressed bytes alive alongside the decoded body.
	// Transfer their reservation instead of refunding memory that is still held.
	decoded.wire, decoded.wireCharged, decoded.wireEncoding = raw.data, raw.charged, enc
	decoded.readStarted, decoded.readElapsed, decoded.readMeasured = raw.readStarted, raw.readElapsed, raw.readMeasured

	req.Header.Del("Content-Encoding")
	req.Header.Del("Content-Length")
	req.ContentLength = int64(len(decoded.data))

	return decoded, nil
}

// Only intermediate blocks are reusable. A returned body (including the raw
// relay representation) must never alias the scratch pool.
var uploadScratch = sync.Pool{New: func() any { return new([requestBodyReadMaxInitCap]byte) }}

func copyUploadChunks(dst []byte, chunks [][]byte, reuseUntil int) int {
	n := 0
	for _, part := range chunks {
		recycle := n < reuseUntil
		n += copy(dst[n:], part)
		if recycle && cap(part) == requestBodyReadMaxInitCap {
			block := (*[requestBodyReadMaxInitCap]byte)(part[:cap(part)])
			clear(block[:])
			uploadScratch.Put(block)
		}
	}
	return n
}

// Start in bounded chunks. For known large bodies, copy just the prefix
// after a third has actually arrived and read the rest into the final slice.
func readRequestBodyChunksWithBudget(ctx context.Context, reader io.Reader, initialCapacity int, contentLength int64) (result requestBodyBuffer, err error) {
	var reserved int64
	defer func() {
		// Chunks and the EOF probe are temporary once the final buffer is
		// assembled. On failure there is no result, so refund all allocations.
		releaseRequestBodyMemory(ctx, reserved-result.charged)
	}()
	capacity := initialCapacity
	var chunks [][]byte
	total := 0
	promote := contentLength >= 4<<20 && contentLength <= 128<<20
	unknown := contentLength <= 0
	// Pooling the entire prefix keeps a third of every large upload live
	// across GC cycles. Bound known-length reuse to two scratch blocks.
	reuseUntil := 0
	if unknown {
		reuseUntil = math.MaxInt
	} else if promote {
		reuseUntil = 2 * requestBodyReadMaxInitCap
	}
	for {
		chunkCapacity := capacity
		if remaining := contentLength - int64(total); remaining >= 0 && remaining < int64(chunkCapacity) {
			chunkCapacity = int(remaining) + 1
		}
		var chunk []byte
		n := 0
		target := int64(0)
		if promote && int64(total)*3 >= contentLength {
			promote = false
			target = contentLength
		} else if unknown && contentLength <= 0 && total >= 8<<20 && total < 128<<20 {
			target = unknownBodyTarget(ctx, int64(total))
		}
		// Keep the incremental path if another request claimed the capacity.
		// The target is a hint only; still probe for EOF and enforce reader limits.
		if target > int64(total) && reserveRequestBodyMemory(ctx, target) == nil {
			chunk = make([]byte, int(target))
			n = copyUploadChunks(chunk, chunks, reuseUntil)
			chunks = nil
			total = 0
			releaseRequestBodyMemory(ctx, reserved)
			reserved = target
			contentLength = target
		}
		if chunk == nil {
			if err := reserveRequestBodyMemory(ctx, int64(chunkCapacity)); err != nil {
				return requestBodyBuffer{}, err
			}
			reserved += int64(chunkCapacity)
			if total < reuseUntil && chunkCapacity == requestBodyReadMaxInitCap && (promote || total > 0) {
				chunk = uploadScratch.Get().(*[requestBodyReadMaxInitCap]byte)[:]
			} else {
				chunk = make([]byte, chunkCapacity)
			}
		}
		var err error
		for n < len(chunk) && err == nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return requestBodyBuffer{}, &RequestBodyReadError{Err: ctxErr, BytesRead: int64(total + n)}
			}
			var read int
			read, err = reader.Read(chunk[n:])
			n += read
		}
		// Report the read error before the context: on HTTP/1 a read deadline
		// also cancels the request context, which would hide the timeout.
		if err != nil && err != io.EOF {
			return requestBodyBuffer{}, &RequestBodyReadError{Err: err, BytesRead: int64(total + n)}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return requestBodyBuffer{}, &RequestBodyReadError{Err: ctxErr, BytesRead: int64(total + n)}
		}
		if n > 0 {
			chunks = append(chunks, chunk[:n])
			total += n
		}
		if err != nil {
			if len(chunks) == 0 {
				return requestBodyBuffer{}, nil
			}
			if len(chunks) == 1 {
				return requestBodyBuffer{data: chunks[0], charged: int64(cap(chunks[0]))}, nil
			}
			if err := reserveRequestBodyMemory(ctx, int64(total)); err != nil {
				return requestBodyBuffer{}, err
			}
			reserved += int64(total)
			body := make([]byte, total)
			copyUploadChunks(body, chunks, reuseUntil)
			return requestBodyBuffer{data: body, charged: int64(total)}, nil
		}
		if capacity < requestBodyReadMaxInitCap {
			capacity *= 2
			if capacity > requestBodyReadMaxInitCap {
				capacity = requestBodyReadMaxInitCap
			}
		}
	}
}

// ReadLenientJSONRequestBodyWithPrealloc reads a request body and normalizes
// JSON string control bytes before strict validation.
func ReadLenientJSONRequestBodyWithPrealloc(req *http.Request, maxNormalizedBytes int64) ([]byte, error) {
	if req == nil {
		return nil, nil
	}
	maxNormalizedBytes = decodedRequestBodyLimit(req, maxNormalizedBytes)
	if maxNormalizedBytes <= 0 {
		maxNormalizedBytes = maxDecompressedBodySize
	}
	// Normalization removes an optional BOM; ingress limits still apply to all
	// decoded bytes and are never increased by this small parsing allowance.
	readLimit := maxNormalizedBytes
	if readLimit <= math.MaxInt64-jsonUTF8BOMLen {
		readLimit += jsonUTF8BOMLen
	}
	body, err := readRequestBodyWithBudget(req, readLimit)
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) && sizeErr.Limit > maxNormalizedBytes &&
			sizeErr.Limit != decodedRequestBodyLimit(req, 0) {
			return nil, &http.MaxBytesError{Limit: maxNormalizedBytes}
		}
		return nil, err
	}
	if observeRequestBody(req, body.data) {
		// Diagnostics may retain this immutable buffer until the handler ends.
		// Its reservation must survive replacement or failed normalization.
		body.charged = 0
	}
	normalized, err := normalizeLenientJSONRequestBody(req.Context(), body.data, maxNormalizedBytes)
	if err != nil {
		if !body.borrowed && body.readMeasured {
			req.Body = &failedUploadBody{ReadCloser: req.Body, started: body.readStarted, elapsed: body.readElapsed}
		}
		body.release(req.Context())
		return nil, err
	}
	if normalized.charged > 0 {
		borrowed := body.borrowed
		normalized.readStarted, normalized.readElapsed, normalized.readMeasured = body.readStarted, body.readElapsed, body.readMeasured
		body.release(req.Context())
		normalized.borrowed = borrowed
		normalized.publish(req)
	} else {
		if !bytes.Equal(body.data, normalized.data) {
			releaseRequestBodyMemory(req.Context(), body.wireCharged)
			body.wire, body.wireCharged, body.wireEncoding = nil, 0, ""
		}
		body.data = normalized.data
		body.publish(req)
	}
	return normalized.data, err
}

func decompressRequestBody(encoding string, raw []byte, limits ...int64) ([]byte, error) {
	var maxBytes int64
	if len(limits) > 0 {
		maxBytes = limits[0]
	}
	body, err := decompressRequestBodyWithBudget(context.Background(), encoding, raw, maxBytes)
	return body.data, err
}

func decompressRequestBodyWithBudget(ctx context.Context, encoding string, raw []byte, maxBytes int64) (requestBodyBuffer, error) {
	if maxBytes <= 0 {
		maxBytes = maxDecompressedBodySize
	}
	var reader io.Reader
	var decodedLength int64 = -1
	switch encoding {
	case "zstd":
		if err := reserveRequestBodyMemory(ctx, maxRequestZstdWindowSize); err != nil {
			return requestBodyBuffer{}, err
		}
		defer releaseRequestBodyMemory(ctx, maxRequestZstdWindowSize)
		dec, err := zstd.NewReader(bytes.NewReader(raw),
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(maxRequestZstdWindowSize),
			zstd.WithDecoderMaxMemory(uint64(max(maxBytes, maxRequestZstdWindowSize))))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer dec.Close()
		reader = dec
		// The first frame's advertised size is only a hint. Concatenated
		// frames still pass through the bounded reader and the EOF probe.
		var header zstd.Header
		if header.Decode(raw) == nil && header.HasFCS && header.FrameContentSize >= 4<<20 &&
			header.FrameContentSize <= uint64(min(maxBytes, 128<<20)) {
			decodedLength = int64(header.FrameContentSize)
		}
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer func() { _ = gr.Close() }()
		reader = gr
	case "deflate":
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer func() { _ = zr.Close() }()
		reader = zr
	default:
		return requestBodyBuffer{}, errors.New("unsupported Content-Encoding")
	}
	// Read one byte past the boundary and validate exact-limit frame trailers.
	bounded := http.MaxBytesReader(nil, io.NopCloser(reader), maxBytes)
	return readRequestBodyChunksWithBudget(ctx, bounded, requestBodyReadInitCap, decodedLength)
}

// NormalizeLenientJSONRequestBody escapes raw control bytes that broken
// OpenAI-compatible clients sometimes place inside JSON strings.
func NormalizeLenientJSONRequestBody(body []byte, maxNormalizedBytes int64) ([]byte, error) {
	normalized, err := normalizeLenientJSONRequestBody(context.Background(), body, maxNormalizedBytes)
	return normalized.data, err
}

func normalizeLenientJSONRequestBody(ctx context.Context, body []byte, maxNormalizedBytes int64) (requestBodyBuffer, error) {
	if err := ctx.Err(); err != nil {
		return requestBodyBuffer{}, err
	}
	if maxNormalizedBytes <= 0 {
		maxNormalizedBytes = maxDecompressedBodySize
	}

	body = trimUTF8BOM(body)
	if len(body) == 0 {
		return requestBodyBuffer{data: body}, nil
	}
	if int64(len(body)) > maxNormalizedBytes {
		return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxNormalizedBytes}
	}

	normalizedSize := int64(len(body))
	inString := false
	escaped := false
	for _, b := range body {
		if inString && isJSONControlByte(b) {
			if maxNormalizedBytes-normalizedSize < 5 {
				return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxNormalizedBytes}
			}
			normalizedSize += 5
			escaped = false
			continue
		}

		switch {
		case escaped:
			escaped = false
		case inString && b == '\\':
			escaped = true
		case b == '"':
			inString = !inString
		}
	}
	if err := ctx.Err(); err != nil {
		return requestBodyBuffer{}, err
	}
	if normalizedSize == int64(len(body)) {
		return requestBodyBuffer{data: body}, nil
	}
	if err := reserveRequestBodyMemory(ctx, normalizedSize); err != nil {
		return requestBodyBuffer{}, err
	}
	// Allocate once after counting expansion, so escaped control bytes cannot
	// bypass the ingress budget through append's geometric capacity growth.
	out := make([]byte, 0, int(normalizedSize))
	inString, escaped = false, false
	for _, b := range body {
		if inString && isJSONControlByte(b) {
			out = appendJSONUnicodeEscape(out, b)
			escaped = false
			continue
		}
		switch {
		case escaped:
			escaped = false
		case inString && b == '\\':
			escaped = true
		case b == '"':
			inString = !inString
		}
		out = append(out, b)
	}
	if err := ctx.Err(); err != nil {
		releaseRequestBodyMemory(ctx, normalizedSize)
		return requestBodyBuffer{}, err
	}
	return requestBodyBuffer{data: out, charged: normalizedSize}, nil
}

func trimUTF8BOM(body []byte) []byte {
	if len(body) >= jsonUTF8BOMLen && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
		return body[jsonUTF8BOMLen:]
	}
	return body
}

func isJSONControlByte(b byte) bool {
	return b < 0x20 || b == 0x7f
}

func appendJSONUnicodeEscape(dst []byte, b byte) []byte {
	const hex = "0123456789abcdef"
	return append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0x0f])
}
