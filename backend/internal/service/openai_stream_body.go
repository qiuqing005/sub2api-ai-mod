package service

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
	"github.com/klauspost/compress/zstd"
)

// The transport may still be reading the upload when the first response is
// flushed. Drop the last reference only after both commit and transport Close.
type openAIStreamUpload struct {
	mu            sync.Mutex
	data          []byte
	segments      *segmentedOpenAIBody
	segmentedZstd bool
	reader        io.Reader
	committed     bool
	closed        bool
}

// SegmentedUpload describes the final transport body, after compression and
// any pre-send fallback. It never exposes the underlying request data.
func (u *openAIStreamUpload) SegmentedUpload() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.segments != nil || u.segmentedZstd
}

func bindLargeOpenAIUpload(req *http.Request, data []byte) {
	if cap(data) < largeOpenAIRequestBytes {
		return
	}
	bindOpenAIStreamUpload(req, data)
}

func bindOpenAIStreamUpload(req *http.Request, data []byte) {
	u := &openAIStreamUpload{data: data, reader: bytes.NewReader(data)}
	req.Body, req.GetBody = u, u.replay
}

// A timeout wrapper can clone the request before compression. Close replay
// on both handles, even if the compressed frame is only a few kilobytes.
func commitOpenAIUploads(req, sent *http.Request) bool {
	original, _ := req.Body.(*openAIStreamUpload)
	closed := original != nil && original.commit()
	if sent != nil && sent != req {
		if wire, ok := sent.Body.(*openAIStreamUpload); ok && wire != original {
			closed = wire.commit() && closed
		}
	}
	return closed
}

func (u *openAIStreamUpload) Read(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return 0, http.ErrBodyReadAfterClose
	}
	return u.reader.Read(p)
}

func (u *openAIStreamUpload) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	u.reader = nil
	if u.committed {
		u.data, u.segments = nil, nil
	}
	return nil
}

func (u *openAIStreamUpload) replay() (io.ReadCloser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.committed {
		return nil, http.ErrBodyReadAfterClose
	}
	if u.segments != nil {
		return io.NopCloser(u.segments.reader()), nil
	}
	return io.NopCloser(bytes.NewReader(u.data)), nil
}

func (u *openAIStreamUpload) commit() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.committed = true
	if u.closed {
		u.data, u.segments = nil, nil
	}
	return u.closed
}

const (
	streamCompressMin  = 8 << 20
	streamFileMin      = 32 << 20
	streamWindow       = 256 << 10
	maxPackedBody      = 8 << 20
	streamOffloadDelay = 250 * time.Millisecond
)

// Bound background work, never the number of live requests. When busy, retain
// the original slice and keep the existing ingress reservation.
var streamBodyWorkers = make(chan struct{}, 4)

// StreamAuditBody owns the original input until a late audit decision or close.
// The worker never accesses the request, gin context, or response writer.
type StreamAuditBody struct {
	done        chan struct{}
	timer       *time.Timer
	raw, packed []byte
	size        int
	file        *sealedtemp.File
	payloadHash string
}

func RetainStreamAuditBody(raw []byte, needPayloadHash bool) *StreamAuditBody {
	disk := len(raw) >= streamFileMin && extensionEnabled(extStreamBodyDisk)
	compress := len(raw) >= streamCompressMin && extensionEnabled(extStreamBodyZstd)
	if !disk && !compress {
		return nil
	}
	b := &StreamAuditBody{done: make(chan struct{}), raw: raw, size: len(raw)}
	// Let short completions and other streams in the same burst flush first.
	b.timer = time.AfterFunc(streamOffloadDelay, func() {
		defer close(b.done)
		select {
		case streamBodyWorkers <- struct{}{}:
			defer func() { <-streamBodyWorkers }()
		default:
			return
		}
		if needPayloadHash {
			b.payloadHash = HashUsageRequestPayload(b.raw)
		}
		if disk {
			if file, err := sealedtemp.New(int64(b.size)); err == nil {
				if _, err = file.Write(b.raw); err == nil && file.Finish() == nil {
					b.file, b.raw = file, nil
					return
				}
				_ = file.Close()
			}
		}
		if compress {
			b.compress()
		}
	})
	return b
}

func (b *StreamAuditBody) finish() {
	if b.timer.Stop() {
		close(b.done)
	}
	<-b.done
}

// PayloadHash is used only when the audit input was also the billing input.
func (b *StreamAuditBody) PayloadHash() string {
	b.finish()
	if b.payloadHash == "" {
		return HashUsageRequestPayload(b.raw)
	}
	return b.payloadHash
}

func (b *StreamAuditBody) compress() {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true),
		zstd.WithWindowSize(streamWindow), zstd.WithEncoderCRC(false))
	if err != nil {
		return
	}
	defer enc.Close()
	// A compressible prefix may be followed by a large binary attachment.
	// Independent frames bound scratch space and DecodeAll reads them in order.
	limit := min(maxPackedBody, b.size-b.size/8)
	var packed, frame []byte
	for start := 0; start < b.size; start += streamWindow {
		end := min(start+streamWindow, b.size)
		frame = enc.EncodeAll(b.raw[start:end], frame[:0])
		if len(packed)+len(frame) >= limit || (start == 0 && len(frame) >= streamWindow*7/8) {
			return
		}
		packed = append(packed, frame...)
	}
	if cap(packed) > limit {
		packed = bytes.Clone(packed)
	}
	b.packed, b.raw = packed, nil
}

func (b *StreamAuditBody) Bytes() ([]byte, error) {
	b.finish()
	if b.file != nil {
		return b.file.Bytes()
	}
	if b.packed == nil {
		return b.raw, nil
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(streamWindow),
		zstd.WithDecoderMaxMemory(uint64(b.size)), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(b.packed, make([]byte, 0, b.size))
	if err != nil {
		return nil, err
	}
	if len(raw) != b.size {
		return nil, errors.New("unexpected retained request size")
	}
	return raw, nil
}

func (b *StreamAuditBody) Close() {
	if b != nil {
		b.finish()
		_ = b.file.Close()
		b.raw, b.packed = nil, nil
	}
}
