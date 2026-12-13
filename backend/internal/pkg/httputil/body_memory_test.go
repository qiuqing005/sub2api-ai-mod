package httputil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/iotest"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type bodyReaderOnly struct{ io.Reader }

func TestLargeBodyNoEarlyPromotion(t *testing.T) {
	const mb = 1 << 20
	budget := NewBodyMemoryBudget(128 * mb)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	read := 0
	reader := requestBodyBudgetReaderFunc(func(p []byte) (int, error) {
		// No speculative full-size allocation, including on a stalled upload.
		require.LessOrEqual(t, requestBodyBudgetUsed(budget), int64(read+mb))
		if read == 10*mb {
			return 0, io.ErrUnexpectedEOF
		}
		read += len(p)
		return len(p), nil
	})
	_, err := readRequestBodyChunksWithBudget(ctx, reader, mb, 64*mb)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Zero(t, requestBodyBudgetUsed(budget))
}

func TestLargeBodyZstdConcatenationAndCommittedRelease(t *testing.T) {
	const size = 6 << 20
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	require.NoError(t, err)
	defer enc.Close()
	data := bytes.Repeat([]byte("x"), size)
	frame := enc.EncodeAll(data, nil)
	frames := append(bytes.Clone(frame), enc.EncodeAll([]byte("end"), nil)...)
	budget := NewBodyMemoryBudget(32 << 20)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	_, err = decompressRequestBodyWithBudget(ctx, "zstd", frames, size)
	var sizeErr *http.MaxBytesError
	require.ErrorAs(t, err, &sizeErr)
	require.Zero(t, requestBodyBudgetUsed(budget))
	_, err = decompressRequestBodyWithBudget(ctx, "zstd", frames[:len(frames)-1], size+3)
	require.Error(t, err)
	require.Zero(t, requestBodyBudgetUsed(budget))
	req := newRequestWithBody(t, frames, "zstd").WithContext(ctx)
	got, err := ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	require.Len(t, got, size+3)
	require.True(t, bytes.Equal(got[:size], data))
	require.Equal(t, "end", string(got[size:]))
	p := req.Body.(*PrereadBody)
	p.readElapsed = 417 * time.Millisecond
	wire, encoding, ok := p.Wire()
	require.True(t, ok && bytes.Equal(wire, frames))
	require.Equal(t, "zstd", encoding)
	ForgetCommittedBody(req)
	ForgetCommittedBody(req)
	require.Nil(t, p.Bytes())
	_, _, ok = p.Wire()
	require.False(t, ok)
	require.Equal(t, int64(417), *RequestBodyReadMillis(req))
	n, err := io.Copy(io.Discard, p)
	require.NoError(t, err)
	require.Zero(t, n)
	require.True(t, bytes.Equal(got[:size], data))
	release()
	require.Zero(t, requestBodyBudgetUsed(budget))
}

func TestReadRequestBodyChunksPreservesContent(t *testing.T) {
	for _, size := range []int{0, 1, 512, 513, 1 << 20, (2 << 20) + 17} {
		body := bytes.Repeat([]byte{'x'}, size)
		for _, declared := range []int64{-1, 0, 1, int64(size), 1 << 40} {
			t.Run(fmt.Sprintf("size_%d_length_%d", size, declared), func(t *testing.T) {
				req := &http.Request{Body: io.NopCloser(bodyReaderOnly{bytes.NewReader(body)}), ContentLength: declared, Header: make(http.Header)}
				got, err := ReadRequestBodyWithPrealloc(req)
				if err != nil || !bytes.Equal(got, body) {
					t.Fatalf("body was lost or changed: %v", err)
				}
			})
		}
	}
}

func TestReadRequestBodyChunksPreservesReadErrors(t *testing.T) {
	for _, readErr := range []error{io.ErrUnexpectedEOF, errors.New("connection reset")} {
		reader := io.MultiReader(bytes.NewReader([]byte("partial")), iotest.ErrReader(readErr))
		req := &http.Request{Body: io.NopCloser(reader), ContentLength: 100, Header: make(http.Header)}
		got, err := ReadRequestBodyWithPrealloc(req)
		if !errors.Is(err, readErr) || got != nil {
			t.Fatalf("truncated body accepted: body=%q err=%v", got, err)
		}
	}
}

func TestReadRequestBodyChunksPreservesMaxBytesReader(t *testing.T) {
	body := bytes.Repeat([]byte{'x'}, (2<<20)+1)
	req := &http.Request{Body: http.MaxBytesReader(nil, io.NopCloser(bytes.NewReader(body)), 2<<20), ContentLength: int64(len(body)), Header: make(http.Header)}
	got, err := ReadRequestBodyWithPrealloc(req)
	var limitErr *http.MaxBytesError
	if !errors.As(err, &limitErr) || limitErr.Limit != 2<<20 || got != nil {
		t.Fatalf("body limit changed: len=%d err=%v", len(got), err)
	}
}

func TestLargeBodyPrefixBudgetAndEOF(t *testing.T) {
	const size = 6 << 20
	payload := bytes.Repeat([]byte("q"), size+1)
	for _, actual := range []int{size, size + 1, size - 1} {
		t.Run(fmt.Sprint(actual), func(t *testing.T) {
			limit := int64(3 * size)
			if actual == size {
				limit = size + size/3
			}
			budget := NewBodyMemoryBudget(limit)
			ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
			defer release()
			r := bytes.NewReader(payload[:actual])
			got, err := readRequestBodyChunksWithBudget(ctx, r, 1<<20, size)
			if err != nil || !bytes.Equal(got.data, payload[:actual]) || budget.used != int64(cap(got.data)) {
				t.Fatalf("len=%d used=%d err=%v", len(got.data), budget.used, err)
			}
			got.release(ctx)
			if budget.used != 0 {
				t.Fatalf("leaked reservation: %d", budget.used)
			}
		})
	}
	budget := NewBodyMemoryBudget(size + size/3)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	r := io.MultiReader(bytes.NewReader(payload[:size-7]), iotest.ErrReader(io.ErrUnexpectedEOF))
	_, err := readRequestBodyChunksWithBudget(ctx, r, 1<<20, size)
	var readErr *RequestBodyReadError
	if !errors.As(err, &readErr) || readErr.BytesRead != size-7 || !errors.Is(err, io.ErrUnexpectedEOF) || budget.used != 0 {
		t.Fatalf("partial body accounting: used=%d err=%v", budget.used, err)
	}
}

func TestLargeBodyPrefixDeclinedAndCancelled(t *testing.T) {
	const mb = 1 << 20
	payload := bytes.Repeat([]byte{'x'}, 2*mb+1)
	budget := NewBodyMemoryBudget(6 * mb)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	// The claimed length will not fit alongside the prefix, but the shorter
	// body still fits via the incremental reader.
	got, err := readRequestBodyChunksWithBudget(ctx, bytes.NewReader(payload), mb, 6*mb)
	if err != nil || !bytes.Equal(got.data, payload) || cap(got.data) != len(payload) {
		t.Fatalf("short read fallback: %v cap=%d", err, cap(got.data))
	}
	got.release(ctx)
	if budget.used != 0 {
		t.Fatalf("leaked fallback reservation: %d", budget.used)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := io.MultiReader(bytes.NewReader(payload), requestBodyBudgetReaderFunc(func([]byte) (int, error) {
		cancel()
		return 0, io.EOF
	}))
	_, err = readRequestBodyChunksWithBudget(cancelCtx, r, mb, 4*mb)
	var readErr *RequestBodyReadError
	if !errors.As(err, &readErr) || readErr.BytesRead != int64(len(payload)) || !errors.Is(err, context.Canceled) || budget.used != 0 {
		t.Fatalf("cancelled promoted read: used=%d err=%v", budget.used, err)
	}
}

func TestUnknownUploadFitsTightBudgetAndKeepsLimits(t *testing.T) {
	const size = 32 << 20
	payload := bytes.Repeat([]byte("x"), size+1)
	for _, test := range []struct {
		name   string
		length int
		budget int64
	}{
		{"complete", size, 48 << 20},
		{"insufficient", size, 24 << 20},
		{"extra byte", size + 1, 48 << 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			budget := NewBodyMemoryBudget(test.budget)
			ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
			defer release()
			req := httptest.NewRequest("POST", "/", io.NopCloser(bytes.NewReader(payload[:test.length]))).WithContext(ctx)
			req.ContentLength = -1
			req.Body = http.MaxBytesReader(nil, req.Body, size)
			body, err := ReadRequestBodyWithPrealloc(req)
			switch test.name {
			case "complete":
				require.NoError(t, err)
				require.True(t, bytes.Equal(body, payload[:size]))
				require.Equal(t, int64(cap(body)), budget.used)
				other := httptest.NewRequest("POST", "/", bytes.NewReader(make([]byte, 3<<20)))
				other.ContentLength = -1
				_, err = ReadRequestBodyWithPrealloc(other)
				require.NoError(t, err)
				require.True(t, bytes.Equal(body, payload[:size]), "scratch cleared a retained body")
			case "insufficient":
				require.ErrorIs(t, err, ErrRequestBodyMemoryBudget)
			case "extra byte":
				var limit *http.MaxBytesError
				require.ErrorAs(t, err, &limit)
			}
			if err != nil {
				require.Nil(t, body)
				require.Zero(t, budget.used)
			}
			release()
			require.Zero(t, budget.used)
		})
	}
}

func BenchmarkUnknownUpload32MiB(b *testing.B) {
	data := make([]byte, 32<<20)
	// A length hint above the promotion ceiling keeps the original unpooled
	// chunk path and never affects this fixture's actual read sizes.
	for _, hint := range []int64{1 << 40, -1} {
		name := "chunks"
		if hint == -1 {
			name = "reuse"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for range b.N {
				got, err := readRequestBodyChunksWithBudget(context.Background(), bytes.NewReader(data), requestBodyReadInitCap, hint)
				if err != nil || len(got.data) != len(data) {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReadLargeBody(b *testing.B) {
	for _, size := range []int{512 << 10, 69 << 20} {
		b.Run(fmt.Sprintf("bytes_%d", size), func(b *testing.B) {
			body := bytes.Repeat([]byte{'x'}, size)
			b.ReportAllocs()
			b.SetBytes(int64(size))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := &http.Request{Body: io.NopCloser(bodyReaderOnly{bytes.NewReader(body)}), ContentLength: int64(size), Header: make(http.Header)}
				got, err := ReadRequestBodyWithPrealloc(req)
				if err != nil || !bytes.Equal(got, body) {
					b.Fatalf("body changed: %v", err)
				}
			}
		})
	}
}
