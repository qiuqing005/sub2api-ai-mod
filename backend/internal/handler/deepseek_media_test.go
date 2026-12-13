package handler

import (
	"bytes"
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"mime/multipart"
	"strings"
	"testing"
)

func TestDeepSeekRecognitionSlotLifetime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	released := make(chan struct{})
	done := wrapReleaseOnDone(context.WithValue(ctx, recognitionSlotOwnerKey{}, true), func() { close(released) })
	cancel()
	select {
	case <-released:
		t.Fatal("released before bounded provider work ended")
	default:
	}
	done()
	done()
	<-released
}

func TestDeepSeekMediaBody(t *testing.T) {
	for _, body := range []string{`{"text":"x","Text":"y"}`, `[]`, `{"text":0}`, `{"text":" "}`, `{"text":"` + strings.Repeat("a", 10001) + `"}`} {
		_, _, err := validateDeepSeekUpload(service.DeepSeekTTS, "application/json", []byte(body))
		require.Error(t, err)
	}
	units, text, err := validateDeepSeekUpload(service.DeepSeekTTS, "application/json", []byte(`{"text":"\u4e2dA"}`))
	require.NoError(t, err)
	require.Equal(t, 3, units)
	require.NotEmpty(t, text)
	for _, fileCount := range []int{0, 1, 2} {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		for i := 0; i < fileCount; i++ {
			p, err := m.CreateFormFile("file", "fixture")
			require.NoError(t, err)
			_, err = p.Write([]byte("fixture"))
			require.NoError(t, err)
		}
		require.NoError(t, m.Close())
		for _, tool := range []service.DeepSeekMediaTool{service.DeepSeekASR, service.DeepSeekOCR} {
			_, _, err := validateDeepSeekUpload(tool, m.FormDataContentType(), b.Bytes())
			require.Equal(t, fileCount != 1, err != nil)
		}
	}
}
