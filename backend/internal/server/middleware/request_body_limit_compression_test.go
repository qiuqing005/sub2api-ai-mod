package middleware

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyLimitCompressedBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const limit = 4096
	for _, encoding := range []string{"identity", "gzip", "x-gzip", "deflate", "zstd"} {
		for _, size := range []int{limit - 1, limit, limit + 1} {
			for _, unknownLength := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/size_%d/unknown_%t", encoding, size, unknownLength), func(t *testing.T) {
					body := bytes.Repeat([]byte{'A'}, size)
					wire := encodeBodyLimitFixture(t, body, encoding)
					observed := false
					router := gin.New()
					router.Use(RequestBodyLimit(limit))
					router.POST("/", func(c *gin.Context) {
						c.Request = httputil.WithRequestBodyObserver(c.Request, func([]byte) { observed = true })
						got, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
						if size > limit {
							var sizeErr *http.MaxBytesError
							require.ErrorAs(t, err, &sizeErr)
							require.Equal(t, int64(limit), sizeErr.Limit)
							require.Nil(t, got)
							require.False(t, observed)
							c.Status(http.StatusRequestEntityTooLarge)
							return
						}
						require.NoError(t, err)
						require.True(t, bytes.Equal(body, got))
						require.True(t, observed)
						c.Status(http.StatusOK)
					})
					req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(wire))
					req.Header.Set("Content-Encoding", encoding)
					if unknownLength {
						req.ContentLength = -1
					}
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)
					if size > limit {
						require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
					} else {
						require.Equal(t, http.StatusOK, rec.Code)
					}
				})
			}
		}
	}
}

func TestRequestBodyLimitNestedDecodedLimitsKeepMinimum(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, limits := range [][2]int64{{1024, 4096}, {4096, 1024}} {
		t.Run(fmt.Sprint(limits), func(t *testing.T) {
			wire := encodeBodyLimitFixture(t, bytes.Repeat([]byte{'A'}, 1025), "gzip")
			router := gin.New()
			router.Use(RequestBodyLimit(limits[0]), RequestBodyLimit(limits[1]))
			router.POST("/", func(c *gin.Context) {
				body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
				var sizeErr *http.MaxBytesError
				if !errors.As(err, &sizeErr) {
					t.Errorf("nested decoded limit bypassed: length=%d err=%v", len(body), err)
					c.Status(http.StatusInternalServerError)
					return
				}
				require.Equal(t, int64(1024), sizeErr.Limit)
				require.Nil(t, body)
				c.Status(http.StatusRequestEntityTooLarge)
			})
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(wire))
			req.Header.Set("Content-Encoding", "gzip")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		})
	}
}

func encodeBodyLimitFixture(t *testing.T, body []byte, encoding string) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch encoding {
	case "gzip", "x-gzip":
		writer := gzip.NewWriter(&buf)
		_, err := writer.Write(body)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	case "deflate":
		writer := zlib.NewWriter(&buf)
		_, err := writer.Write(body)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	case "zstd":
		writer, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
		require.NoError(t, err)
		defer writer.Close()
		return writer.EncodeAll(body, nil)
	default:
		return body
	}
	return buf.Bytes()
}
