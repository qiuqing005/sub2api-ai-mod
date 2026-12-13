package httputil

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInterruptedUploadKeepsDurationWithoutPublishingPartialData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		req := httptest.NewRequest("POST", "/", r)
		go func() {
			_, _ = w.Write([]byte("hello"))
			time.Sleep(3 * time.Second)
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
		}()
		data, err := ReadLenientJSONRequestBodyWithPrealloc(req, 4096)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Nil(t, data)
		require.Equal(t, new(int64(3000)), RequestBodyReadMillis(req))
		_, preread := req.Body.(*PrereadBody)
		require.False(t, preread)
		require.NoError(t, req.Body.Close())
	})
}

func TestSlowWireReadSurvivesDecodeNormalizeAndReplay(t *testing.T) {
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	_, err := z.Write([]byte("{\"s\":\"line\nwrap\"}"))
	require.NoError(t, err)
	require.NoError(t, z.Close())
	r, w := io.Pipe()
	defer r.Close()
	req := httptest.NewRequest("POST", "/", r)
	req.Header.Set("Content-Encoding", "gzip")
	require.Nil(t, RequestBodyReadMillis(req))
	go func() {
		time.Sleep(30 * time.Millisecond)
		_, _ = w.Write(packed.Bytes())
		_ = w.Close()
	}()
	body, err := ReadLenientJSONRequestBodyWithPrealloc(req, 4096)
	require.NoError(t, err)
	require.JSONEq(t, `{"s":"line\nwrap"}`, string(body))
	first := RequestBodyReadMillis(req)
	require.NotNil(t, first)
	require.GreaterOrEqual(t, *first, int64(25))
	req.Body = NewPrereadBodyFrom(req.Body, []byte("{}"))
	_, err = ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	require.Equal(t, first, RequestBodyReadMillis(req))
	req.Body = NewPrereadBody(nil)
	require.Nil(t, RequestBodyReadMillis(req))
}
