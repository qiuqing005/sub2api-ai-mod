package httputil

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyObserverSeesDecodedBufferWithoutCopy(t *testing.T) {
	for _, encoding := range []string{"", "gzip", "deflate", "zstd", "preread"} {
		t.Run("encoding="+encoding, func(t *testing.T) {
			body := []byte(`{"input":"` + strings.Repeat("prompt ", 1000) + `"}`)
			wire := body
			var buf bytes.Buffer
			switch encoding {
			case "gzip", "deflate":
				var writer io.WriteCloser = gzip.NewWriter(&buf)
				if encoding == "deflate" {
					writer = zlib.NewWriter(&buf)
				}
				_, err := writer.Write(body)
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				wire = buf.Bytes()
			case "zstd":
				writer, err := zstd.NewWriter(nil)
				require.NoError(t, err)
				wire = writer.EncodeAll(body, nil)
				writer.Close()
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
			if encoding == "preread" {
				req.Body = NewPrereadBody(body)
			} else {
				req.Header.Set("Content-Encoding", encoding)
			}
			var observed []byte
			calls := 0
			req = WithRequestBodyObserver(req, func(decoded []byte) {
				observed = decoded
				calls++
			})
			got, err := ReadRequestBodyWithPrealloc(req)
			require.NoError(t, err)
			require.Equal(t, body, got)
			require.Equal(t, body, observed)
			require.Same(t, &got[0], &observed[0], "diagnostics must reuse the existing buffer")
			preread := req.Body.(*PrereadBody)
			require.Same(t, &preread.Bytes()[0], &observed[0])
			cached, err := ReadRequestBodyWithPrealloc(req)
			require.NoError(t, err)
			require.Same(t, &cached[0], &observed[0])
			require.Equal(t, 2, calls)
		})
	}
}

type failingObservedBody struct{}

func (failingObservedBody) Read(p []byte) (int, error) {
	return copy(p, `{}`), io.ErrUnexpectedEOF
}
func (failingObservedBody) Close() error { return nil }

func TestRequestBodyObserverDoesNotObserveFailedReads(t *testing.T) {
	for _, encoding := range []string{"read-error", "gzip", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("invalid-compressed-data"))
			if encoding == "read-error" {
				req.Body = failingObservedBody{}
			} else {
				req.Header.Set("Content-Encoding", encoding)
			}
			calls := 0
			req = WithRequestBodyObserver(req, func([]byte) { calls++ })
			body, err := ReadRequestBodyWithPrealloc(req)
			require.Error(t, err)
			if encoding == "read-error" {
				require.True(t, errors.Is(err, io.ErrUnexpectedEOF))
			}
			require.Nil(t, body)
			require.Zero(t, calls)
		})
	}
}

func TestRequestBodyObserverNilIsNoop(t *testing.T) {
	require.Nil(t, WithRequestBodyObserver(nil, func([]byte) {}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
	require.Same(t, req, WithRequestBodyObserver(req, nil))
}

func BenchmarkRequestBodyObserverCached512KiB(b *testing.B) {
	for _, observe := range []bool{false, true} {
		name := "baseline"
		if observe {
			name = "observer"
		}
		b.Run(name, func(b *testing.B) {
			body := bytes.Repeat([]byte("x"), 512*1024)
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Body = NewPrereadBody(body)
			var captured []byte
			if observe {
				req = WithRequestBodyObserver(req, func(decoded []byte) { captured = decoded })
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := ReadRequestBodyWithPrealloc(req); err != nil {
					b.Fatal(err)
				}
			}
			if observe && len(captured) != len(body) {
				b.Fatal("observer missed cached request")
			}
		})
	}
}
