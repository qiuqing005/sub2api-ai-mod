//go:build unit

package geminicli

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestGeminiOAuthDriveAndResourceManagerTransport(t *testing.T) {
	id := browserid.Identity{AccountID: 31, Generation: 1, TemplateID: "ff120-win10", Revision: 1, Language: "en-GB"}
	client, err := browserid.NewClient(id, browserid.Options{NativeAPI: true}, nil)
	require.NoError(t, err)
	ctx := browserid.WithOperation(context.Background(), &browserid.Lease{Client: client, Identity: id})
	calls := 0
	client.GetTransport().WrapRoundTripFunc(func(http.RoundTripper) req.HttpRoundTripFunc {
		return func(r *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, "/drive/v3/about", r.URL.Path)
			require.Equal(t, "storageQuota", r.URL.Query().Get("fields"))
			require.Equal(t, "Bearer local-access", r.Header.Get("Authorization"))
			require.Equal(t, "Go-http-client/1.1", r.UserAgent())
			require.Equal(t, "en-GB,en;q=0.9", r.Header.Get("Accept-Language"))
			require.Empty(t, r.Header.Get("Cookie"))
			require.Empty(t, r.Header.Get("Sec-Fetch-Mode"))
			deadline, ok := r.Context().Deadline()
			require.True(t, ok)
			require.WithinDuration(t, time.Now().Add(10*time.Second), deadline, time.Second)
			return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(strings.NewReader(`{"storageQuota":{"limit":"99","usage":"42"}}`))}, nil
		}
	})
	quota, err := NewDriveClient().GetStorageQuota(ctx, "local-access", "invalid://fallback.invalid")
	require.NoError(t, err)
	require.Equal(t, &DriveStorageInfo{Limit: 99, Usage: 42}, quota)

	manager, err := OAuthHTTPClient(ctx, "", 30*time.Second, true)
	require.NoError(t, err)
	require.Equal(t, 30*time.Second, manager.Timeout)
	_, err = manager.Get("https://127.0.0.1/v1/projects")
	require.ErrorContains(t, err, "not allowed")
	require.Equal(t, 1, calls, "private destination must be rejected before transport")
	require.Zero(t, client.GetClient().Timeout)
}
