package antigravity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustNewClient(t *testing.T, proxyURL string) *Client {
	t.Helper()
	client, err := NewClient(proxyURL)
	require.NoError(t, err)
	return client
}

func TestRetrieveUserQuotaSummaryUsesSummaryResourceAndProject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "POST", r.Method)
		require.Equal(t, "/v1internal:retrieveUserQuotaSummary", r.URL.Path)
		require.Equal(t, "Bearer fixture", r.Header.Get("Authorization"))
		require.NotEmpty(t, r.Header.Get("User-Agent"))
		var body map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "project-fixture", body["project"])
		_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"a","window":"5h","remainingFraction":0.998}]}]}`))
	}))
	defer server.Close()
	client := &Client{httpClient: server.Client()}
	result, err := client.RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "fixture", "project-fixture", 4096)
	require.NoError(t, err)
	require.Len(t, result.Groups, 1)
	require.Equal(t, "Gemini Models", result.Groups[0].DisplayName)
	require.InDelta(t, 0.998, result.Groups[0].Buckets[0].RemainingFraction, 1e-8)
}

func TestQuotaSummaryDecodesAliasesAndUnknownFractions(t *testing.T) {
	var result QuotaSummaryResponse
	require.NoError(t, json.Unmarshal([]byte(`{"groups":[{"display_name":"Pool","buckets":[
	 {"bucket_id":"a","display_name":"Weekly","remaining_fraction":"0.75","reset_time":"2099-01-01T00:00:00Z"},
	 {"remainingFraction":0},{"remainingFraction":null},{"remainingFraction":2},{"remainingFraction":"NaN"},{}
	]}]}`), &result))
	require.Equal(t, "Pool", result.Groups[0].DisplayName)
	buckets := result.Groups[0].Buckets
	require.False(t, buckets[0].Unknown)
	require.Equal(t, 0.75, buckets[0].RemainingFraction)
	require.Equal(t, "a", buckets[0].BucketID)
	require.Equal(t, "Weekly", buckets[0].DisplayName)
	require.False(t, buckets[1].Unknown, "explicit zero means exhausted")
	for _, b := range buckets[2:] {
		require.True(t, b.Unknown, "missing/invalid is not exhaustion")
	}
}

func TestQuotaSummaryRejectsRedirectMalformedAndOversize(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		limit  int64
	}{
		{"missing groups", 200, `{"models":{}}`, 4096},
		{"malformed", 200, `{`, 4096}, {"forbidden", 403, `denied`, 4096},
		{"redirect", 302, ``, 4096}, {"oversized", 200, `{"groups":[]}`, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "https://example.invalid/credential-leak")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, err := (&Client{httpClient: server.Client()}).RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "fixture", "project", tc.limit)
			require.Error(t, err)
		})
	}
}

// The shape Google returned for a consumer Ultra account on 2026-11-04.
const quotaSummaryBody = `{
  "groups": [
    {"buckets": [
       {"bucketId": "gemini-weekly", "displayName": "Weekly Limit Remaining", "window": "weekly",
        "resetTime": "2026-11-11T15:52:48Z", "remainingFraction": 0.75},
       {"bucketId": "gemini-5h", "displayName": "Five Hour Limit Remaining", "window": "5h",
        "resetTime": "2026-11-04T20:52:48Z", "remainingFraction": 0.4}],
     "displayName": "Gemini Models", "description": "Models within this group: Gemini Flash, Gemini Pro"},
    {"buckets": [
       {"bucketId": "3p-weekly", "window": "weekly", "resetTime": "2026-11-11T15:52:48Z", "remainingFraction": 1},
       {"bucketId": "3p-5h", "window": "5h", "remainingFraction": 1}],
     "displayName": "Claude and GPT models"}
  ],
  "description": "Within each group, models share a weekly limit and a 5-hour limit."
}`

func TestClient_RetrieveUserQuotaSummaryFromURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:retrieveUserQuotaSummary" || r.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("unexpected authorization header")
		}
		var body FetchAvailableModelsRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Project != "proj" {
			t.Errorf("unexpected project: %+v, %v", body, err)
		}
		_, _ = w.Write([]byte(quotaSummaryBody))
	}))
	defer server.Close()

	client := mustNewClient(t, "")
	summary, err := client.RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "tok", "proj")
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if len(summary.Groups) != 2 || summary.Groups[0].DisplayName != "Gemini Models" {
		t.Fatalf("groups: %+v", summary.Groups)
	}
	weekly := summary.Groups[0].Buckets[0]
	if weekly.BucketID != "gemini-weekly" || weekly.Window != "weekly" || weekly.RemainingFraction != 0.75 ||
		weekly.ResetTime != "2026-11-11T15:52:48Z" {
		t.Fatalf("weekly bucket: %+v", weekly)
	}
	if summary.Groups[1].Buckets[1].ResetTime != "" {
		t.Fatalf("a bucket without resetTime keeps it empty")
	}
}

func TestClient_RetrieveUserQuotaSummaryFromURL_Errors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{http.StatusForbidden, `{"error":{"code":403}}`}, {http.StatusInternalServerError, `{}`}, {http.StatusOK, `not json`}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		client := mustNewClient(t, "")
		if _, err := client.RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "tok", "proj"); err == nil {
			t.Errorf("status %d body %q must be an error", tc.status, tc.body)
		}
		server.Close()
	}
}
