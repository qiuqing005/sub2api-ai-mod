package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
	"github.com/klauspost/compress/zstd"
)

// The transport may still be reading the upload when the first response is
// flushed. Drop the last reference only after both commit and transport Close.
type openAIStreamUpload struct {
	mu        sync.Mutex
	data      []byte
	segments  *segmentedOpenAIBody
	reader    io.Reader
	committed bool
	closed    bool
	replays   int
}

// A redirect may still be uploading after the original request closed. Use
// the owner's lock so a commit cannot race a new GetBody or a replay Close.
type openAIUploadReplay struct {
	owner  *openAIStreamUpload
	reader io.Reader
}

func (r *openAIUploadReplay) Read(p []byte) (int, error) {
	r.owner.mu.Lock()
	defer r.owner.mu.Unlock()
	if r.reader == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return r.reader.Read(p)
}

func (r *openAIUploadReplay) Close() error {
	r.owner.mu.Lock()
	defer r.owner.mu.Unlock()
	if r.reader != nil {
		r.reader = nil
		r.owner.replays--
	}
	return nil
}

// SegmentedUpload describes the final transport body, after compression and
// any pre-send fallback. It never exposes the underlying request data.
func (u *openAIStreamUpload) SegmentedUpload() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.segments != nil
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
		wire, _ := sent.Body.(*openAIStreamUpload)
		if replay, ok := sent.Body.(*openAIUploadReplay); ok {
			wire = replay.owner
		}
		if wire != nil && wire != original {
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
	r := &openAIUploadReplay{owner: u}
	if u.segments == nil {
		r.reader = bytes.NewReader(u.data)
	} else {
		r.reader = u.segments.reader()
	}
	u.replays++
	return r, nil
}

func (u *openAIStreamUpload) commit() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.committed = true
	if u.closed {
		u.data, u.segments = nil, nil
	}
	return u.closed && u.replays == 0
}

const (
	streamCompressMin  = 8 << 20
	streamFileMin      = 32 << 20
	streamWindow       = 256 << 10
	maxPackedBody      = 8 << 20
	streamOffloadDelay = 250 * time.Millisecond
)

// Bound background work, never the number of live requests. At most two more
// batches can wait once for a busy slot, retaining the original reservation.
var streamBodyWorkers atomic.Int32
var streamBodyWaiters = make(chan struct{}, 2*maxStreamWorkers)
var streamEncoders sync.Pool

type auditCompressor struct {
	enc   *zstd.Encoder
	frame []byte
}

func tryStreamWorker(limit int32) bool {
	for {
		busy := streamBodyWorkers.Load()
		if busy >= limit {
			return false
		}
		if streamBodyWorkers.CompareAndSwap(busy, busy+1) {
			return true
		}
	}
}

// StreamAuditBody owns the original input until a late audit decision or close.
// The worker never accesses the request, gin context, or response writer.
type StreamAuditBody struct {
	done        chan struct{}
	stop        chan struct{}
	stopOnce    sync.Once
	timer       *time.Timer
	raw         []byte
	packed      [][]byte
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
	delay := streamOffloadDelay
	if extensionEnabled(extSmartResources) {
		now := time.Now()
		auditResources.requestSample(now)
		_, delay = auditResources.current(now).policy()
	}
	b := &StreamAuditBody{done: make(chan struct{}), stop: make(chan struct{}), raw: raw, size: len(raw)}
	// Let short completions and other streams in the same burst flush first.
	b.timer = time.AfterFunc(delay, func() {
		defer close(b.done)
		for attempt := 0; ; attempt++ {
			var pressure streamPressure
			if extensionEnabled(extSmartResources) {
				pressure = auditResources.current(time.Now())
			}
			limit, _ := pressure.policy()
			disk = disk && !pressure.disk && extensionEnabled(extStreamBodyDisk)
			compress = compress && extensionEnabled(extStreamBodyZstd)
			if (!disk && !compress) || limit == 0 {
				return
			}
			if tryStreamWorker(limit) {
				break
			}
			if attempt != 0 || pressure.cpu || !b.waitForOffload() {
				return
			}
		}
		defer streamBodyWorkers.Add(-1)
		if needPayloadHash {
			h := sha256.New()
			if !b.writeChunks(h) {
				return
			}
			b.payloadHash = hex.EncodeToString(h.Sum(nil))
		}
		if disk && !b.stopped() {
			if file, err := sealedtemp.New(int64(b.size)); err == nil {
				if b.writeChunks(file) && file.Finish() == nil {
					b.file, b.raw = file, nil
					return
				}
				_ = file.Close()
			}
		}
		if compress && !b.stopped() {
			b.compress()
		}
	})
	return b
}

func (b *StreamAuditBody) stopped() bool {
	select {
	case <-b.stop:
		return true
	default:
		return false
	}
}

// Bytes and PayloadHash also stop the worker. Only publish complete results;
// an interrupted pass must leave the immutable original available to both.
func (b *StreamAuditBody) writeChunks(w io.Writer) bool {
	for start := 0; start < len(b.raw); start += streamWindow {
		if b.stopped() {
			return false
		}
		part := b.raw[start:min(start+streamWindow, len(b.raw))]
		if n, err := w.Write(part); err != nil || n != len(part) {
			return false
		}
	}
	return !b.stopped()
}

func (b *StreamAuditBody) waitForOffload() bool {
	select {
	case streamBodyWaiters <- struct{}{}:
		defer func() { <-streamBodyWaiters }()
	default:
		return false
	}
	timer := time.NewTimer(120 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-b.stop:
		return false
	case <-timer.C:
		return true
	}
}

func (b *StreamAuditBody) finish() {
	b.stopOnce.Do(func() {
		close(b.stop)
		if b.timer.Stop() {
			close(b.done)
		}
	})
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
	scratch, _ := streamEncoders.Get().(*auditCompressor)
	if scratch == nil {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true),
			zstd.WithWindowSize(streamWindow), zstd.WithEncoderCRC(false))
		if err != nil {
			return
		}
		scratch = &auditCompressor{enc: enc}
	}
	defer func() {
		clear(scratch.frame[:cap(scratch.frame)])
		scratch.frame = scratch.frame[:0]
		streamEncoders.Put(scratch)
	}()
	// A compressible prefix may be followed by a large binary attachment.
	// Keep each frame at its actual length instead of repeatedly copying all
	// preceding frames into a growing slice that stays live for the stream.
	limit := min(maxPackedBody, b.size-b.size/8)
	packed := make([][]byte, 0, (b.size+streamWindow-1)/streamWindow)
	var total int
	for start := 0; start < b.size; start += streamWindow {
		if b.stopped() {
			return
		}
		end := min(start+streamWindow, b.size)
		scratch.frame = scratch.enc.EncodeAll(b.raw[start:end], scratch.frame[:0])
		total += len(scratch.frame)
		if total >= limit || (start == 0 && len(scratch.frame) >= streamWindow*7/8) {
			return
		}
		packed = append(packed, bytes.Clone(scratch.frame))
	}
	if !b.stopped() {
		b.packed, b.raw = packed, nil
	}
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
	raw := make([]byte, 0, b.size)
	for _, frame := range b.packed {
		end := min(len(raw)+streamWindow, b.size)
		raw, err = dec.DecodeAll(frame, raw)
		if err != nil {
			return nil, err
		}
		if len(raw) != end {
			return nil, errors.New("unexpected retained frame size")
		}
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
