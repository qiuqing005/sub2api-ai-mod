package service

import (
	"bytes"
	"context"
	"io"

	"github.com/klauspost/compress/zstd"
)

type codexFrameKey struct{}

type codexFrameOptions struct {
	device, segmented, fast, compact bool
}

type codexCompressedFrame struct {
	wire   []byte
	blocks *segmentedOpenAIBody
}

func (f codexCompressedFrame) size() int64 {
	if f.blocks != nil {
		return f.blocks.size()
	}
	return int64(len(f.wire))
}

// Owned by one synchronous Forward loop. Never cache a request, headers, an
// upload reader, or plaintext. Only the existing reset branches can arm it.
type codexRetryFrame struct {
	accountID int64
	options   codexFrameOptions
	size      int64
	frame     codexCompressedFrame
	armed     bool
}

func (r *codexRetryFrame) clear() {
	if r != nil {
		*r = codexRetryFrame{}
	}
}

func (r *codexRetryFrame) allowReset() {
	if r != nil && r.size > 0 {
		r.armed = true
	}
}

func codexFrameFor(ctx context.Context, p codexCompressionPolicy) *codexRetryFrame {
	if !p.reuse {
		return nil
	}
	r, _ := ctx.Value(codexFrameKey{}).(*codexRetryFrame)
	return r
}

func (r *codexRetryFrame) remember(accountID, size int64, options codexFrameOptions, f codexCompressedFrame) {
	if r == nil {
		return
	}
	r.clear()
	// On highly repetitive input, verifying a frame costs more than recompressing it.
	if accountID <= 0 || size < largeOpenAIRequestBytes || f.size() > maxPackedBody || f.size() < size/64 {
		return
	}
	*r = codexRetryFrame{accountID: accountID, size: size, options: options, frame: f}
}

// Compare against the actual previous wire, even when a caller has edited
// the same backing array in place. Pay for a streaming decode only on reset;
// the common path holds no second plaintext or digest.
func (r *codexRetryFrame) take(ctx context.Context, accountID, size int64, options codexFrameOptions, body []byte, segments *segmentedOpenAIBody) (codexCompressedFrame, bool) {
	if r == nil || !r.armed {
		return codexCompressedFrame{}, false
	}
	defer r.clear()
	if ctx.Err() != nil || r.accountID != accountID || r.options != options || r.size != size {
		return codexCompressedFrame{}, false
	}
	var src io.Reader = bytes.NewReader(r.frame.wire)
	if r.frame.blocks != nil {
		src = r.frame.blocks.reader()
	}
	d, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
		zstd.WithDecodeBuffersBelow(0), zstd.WithDecoderMaxWindow(segmentZstdWindow))
	if err != nil {
		return codexCompressedFrame{}, false
	}
	defer d.Close()
	parts := [][]byte{body}
	if segments != nil {
		parts = segments.parts
	}
	var buf [32 << 10]byte
	var compared int64
	for _, part := range parts {
		for len(part) != 0 {
			chunk := buf[:min(len(buf), len(part))]
			if ctx.Err() != nil {
				return codexCompressedFrame{}, false
			}
			if _, err := io.ReadFull(d, chunk); err != nil || !bytes.Equal(chunk, part[:len(chunk)]) {
				return codexCompressedFrame{}, false
			}
			compared += int64(len(chunk))
			part = part[len(chunk):]
		}
	}
	if n, err := d.Read(buf[:1]); n != 0 || err != io.EOF || compared != size || ctx.Err() != nil {
		return codexCompressedFrame{}, false
	}
	return r.frame, true
}
