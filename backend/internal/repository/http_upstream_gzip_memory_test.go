package repository

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func BenchmarkUpstreamGzipLargeRequest(b *testing.B) {
	s := newGzipTestService("local.invalid")
	payload := `{"input":"` + strings.Repeat("Local test data ", 1<<19) + `"}`
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req, err := http.NewRequest(http.MethodPost, "https://local.invalid/v1/messages", strings.NewReader(payload))
		if err != nil {
			b.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		out := s.gzipUpstreamRequestBody(req)
		if out == req {
			b.Fatal("expected gzip request")
		}
		_, _ = io.Copy(io.Discard, out.Body)
		_ = out.Body.Close()
	}
}
