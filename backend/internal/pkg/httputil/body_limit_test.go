package httputil

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestDecodedBodyLimitRejectsWithoutPublishingPartialBody(t *testing.T) {
	for _, encoding := range []string{"gzip", "x-gzip", "deflate", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			wire := encodeDecodedLimitFixture(t, bytes.Repeat([]byte{'A'}, 1025), encoding)
			req := WithDecodedRequestBodyLimit(newRequestWithBody(t, wire, encoding), 1024)
			observed := false
			req = WithRequestBodyObserver(req, func([]byte) { observed = true })
			got, err := ReadRequestBodyWithPrealloc(req)
			var sizeErr *http.MaxBytesError
			require.ErrorAs(t, err, &sizeErr)
			require.Equal(t, int64(1024), sizeErr.Limit)
			require.Nil(t, got)
			require.False(t, observed)
			require.Equal(t, encoding, req.Header.Get("Content-Encoding"))
			require.Equal(t, int64(len(wire)), req.ContentLength)
			_, published := req.Body.(*PrereadBody)
			require.False(t, published)
		})
	}
}

func TestDecodedBodyLimitValidatesTrailersAtExactLimit(t *testing.T) {
	body := bytes.Repeat([]byte{'A'}, 1024)
	for _, encoding := range []string{"gzip", "deflate", "zstd"} {
		for _, truncated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/truncated_%t", encoding, truncated), func(t *testing.T) {
				wire := encodeDecodedLimitFixture(t, body, encoding)
				if truncated {
					wire = wire[:len(wire)-1]
				} else {
					wire[len(wire)-1] ^= 0xff
				}
				req := WithDecodedRequestBodyLimit(newRequestWithBody(t, wire, encoding), int64(len(body)))
				got, err := ReadRequestBodyWithPrealloc(req)
				require.Error(t, err)
				var sizeErr *http.MaxBytesError
				require.False(t, errors.As(err, &sizeErr), "corrupt data must not be reported as a size overflow")
				require.Nil(t, got)
			})
		}
	}
}

func TestDecodedBodyLimitCountsConcatenatedFrames(t *testing.T) {
	for _, encoding := range []string{"gzip", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			frame := encodeDecodedLimitFixture(t, bytes.Repeat([]byte{'A'}, 600), encoding)
			wire := append(append([]byte(nil), frame...), frame...)
			req := WithDecodedRequestBodyLimit(newRequestWithBody(t, wire, encoding), 1024)
			got, err := ReadRequestBodyWithPrealloc(req)
			var sizeErr *http.MaxBytesError
			require.ErrorAs(t, err, &sizeErr)
			require.Equal(t, int64(1024), sizeErr.Limit)
			require.Nil(t, got)
		})
	}
}

func TestDecodedBodyLimitPrereadCannotBypassTighterLimit(t *testing.T) {
	body := bytes.Repeat([]byte{'A'}, 1025)
	req := WithDecodedRequestBodyLimit(newRequestWithBody(t, nil, ""), 1024)
	req.Body = NewPrereadBody(body)
	got, err := ReadRequestBodyWithPrealloc(req)
	var sizeErr *http.MaxBytesError
	require.ErrorAs(t, err, &sizeErr)
	require.Equal(t, int64(1024), sizeErr.Limit)
	require.Nil(t, got)
}

func TestDecodedBodyLimitNormalizationCannotLoosenIngressLimit(t *testing.T) {
	req := WithDecodedRequestBodyLimit(newRequestWithBody(t, []byte("{\"text\":\"a\nb\"}"), ""), 16)
	got, err := ReadLenientJSONRequestBodyWithPrealloc(req, 4096)
	var sizeErr *http.MaxBytesError
	require.ErrorAs(t, err, &sizeErr)
	require.Equal(t, int64(16), sizeErr.Limit)
	require.Nil(t, got)
}

func TestDecodedBodyLimitLenientBOMCompatibility(t *testing.T) {
	body := []byte{0xef, 0xbb, 0xbf, '{', '}'}
	for _, encoding := range []string{"identity", "gzip", "deflate", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			wire := encodeDecodedLimitFixture(t, body, encoding)
			req := newRequestWithBody(t, wire, encoding)
			got, err := ReadLenientJSONRequestBodyWithPrealloc(req, 2)
			require.NoError(t, err)
			require.Equal(t, "{}", string(got))

			req = WithDecodedRequestBodyLimit(newRequestWithBody(t, wire, encoding), 2)
			got, err = ReadLenientJSONRequestBodyWithPrealloc(req, 4096)
			var sizeErr *http.MaxBytesError
			require.ErrorAs(t, err, &sizeErr)
			require.Equal(t, int64(2), sizeErr.Limit)
			require.Nil(t, got)

			req = WithDecodedRequestBodyLimit(newRequestWithBody(t, wire, encoding), 4)
			got, err = ReadLenientJSONRequestBodyWithPrealloc(req, 2)
			require.ErrorAs(t, err, &sizeErr)
			require.Equal(t, int64(4), sizeErr.Limit, "the BOM allowance must not loosen the real ingress limit")
			require.Nil(t, got)
		})
	}
}

func TestDecodedBodyLimitLenientReportsNormalizedLimit(t *testing.T) {
	for _, encoding := range []string{"identity", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			wire := encodeDecodedLimitFixture(t, []byte(`{"input":"too long"}`), encoding)
			got, err := ReadLenientJSONRequestBodyWithPrealloc(newRequestWithBody(t, wire, encoding), 2)
			var sizeErr *http.MaxBytesError
			require.ErrorAs(t, err, &sizeErr)
			require.Equal(t, int64(2), sizeErr.Limit)
			require.Nil(t, got)
		})
	}
}

func TestDecodedBodyLimitLenientLargeLimitDoesNotOverflow(t *testing.T) {
	body := []byte{0xef, 0xbb, 0xbf, '{', '}'}
	got, err := ReadLenientJSONRequestBodyWithPrealloc(newRequestWithBody(t, body, ""), 1<<63-1)
	require.NoError(t, err)
	require.Equal(t, "{}", string(got))
}

func TestDecodedBodyLimitDefaultStillBoundsUnconfiguredCallers(t *testing.T) {
	body := bytes.Repeat([]byte{'A'}, maxDecompressedBodySize+1)
	wire := encodeDecodedLimitFixture(t, body, "gzip")
	got, err := ReadRequestBodyWithPrealloc(newRequestWithBody(t, wire, "gzip"))
	var sizeErr *http.MaxBytesError
	require.ErrorAs(t, err, &sizeErr)
	require.Equal(t, int64(maxDecompressedBodySize), sizeErr.Limit)
	require.Nil(t, got)
}

func TestDecodedBodyLimitLenientReaderUsesExplicitLimit(t *testing.T) {
	body := append([]byte(`{"input":"`), bytes.Repeat([]byte{'A'}, maxDecompressedBodySize+1)...)
	body = append(body, '"', '}')
	wire := encodeDecodedLimitFixture(t, body, "gzip")
	req := newRequestWithBody(t, wire, "gzip")
	got, err := ReadLenientJSONRequestBodyWithPrealloc(req, 256<<20)
	require.NoError(t, err)
	require.True(t, bytes.Equal(body, got))
	preread, ok := req.Body.(*PrereadBody)
	require.True(t, ok)
	storedWire, encoding, ok := preread.Wire()
	require.True(t, ok)
	require.Equal(t, "gzip", encoding)
	require.True(t, bytes.Equal(wire, storedWire))
}

func encodeDecodedLimitFixture(t *testing.T, body []byte, encoding string) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch encoding {
	case "identity":
		return body
	case "gzip", "x-gzip":
		writer, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		require.NoError(t, err)
		_, err = writer.Write(body)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	case "deflate":
		writer := zlib.NewWriter(&buf)
		_, err := writer.Write(body)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	case "zstd":
		writer, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
		require.NoError(t, err)
		defer writer.Close()
		return writer.EncodeAll(body, nil)
	default:
		t.Fatalf("unsupported test encoding: %s", encoding)
	}
	return buf.Bytes()
}
