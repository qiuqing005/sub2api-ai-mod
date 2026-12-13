//go:build unit

package handler

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type mediaHTTPFixture struct {
	service.HTTPUpstream
	client *http.Client
	calls  atomic.Int64
}

func (f *mediaHTTPFixture) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	f.calls.Add(1)
	return f.client.Do(req)
}

func TestDeepSeekMediaNativeHTTPFlow(t *testing.T) {
	for _, tc := range []struct {
		name, platform          string
		unset, truncate, denied bool
		status                  int
		calls                   int64
	}{
		{"success", service.PlatformDeepseek, false, false, false, 200, 1},
		{"asr", service.PlatformDeepseek, false, false, false, 200, 1},
		{"ocr", service.PlatformDeepseek, false, false, false, 200, 1},
		{"ocr error after heartbeat", service.PlatformDeepseek, false, false, false, 200, 1},
		{"missing price", service.PlatformDeepseek, true, false, false, 503, 0},
		{"wrong platform", service.PlatformOpenAI, false, false, false, 404, 0},
		{"disallowed tool", service.PlatformDeepseek, false, false, true, 404, 0},
		{"truncated stream", service.PlatformDeepseek, false, true, false, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := service.DeepSeekTTS
			want := "audio"
			if tc.name == "asr" {
				tool = service.DeepSeekASR
				want = `{"text":"heard","duration_ms":1001}`
			}
			if strings.HasPrefix(tc.name, "ocr") {
				tool = service.DeepSeekOCR
				want = `{"page_count":2,"pages":["one","two"]}`
			}
			heartbeatSeen := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tool.Path() || r.Header.Get("Authorization") != "Bearer media-test" {
					http.Error(w, "wrong route", 400)
					return
				}
				if tool != service.DeepSeekTTS {
					f, _, err := r.FormFile("file")
					if err != nil {
						http.Error(w, "bad upload", 400)
						return
					}
					defer f.Close()
					b, err := io.ReadAll(f)
					if err != nil || string(b) != "sample" {
						http.Error(w, "bad file", 400)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if tool == service.DeepSeekOCR {
						_, _ = io.WriteString(w, "\n")
						w.(http.Flusher).Flush()
						select {
						case <-heartbeatSeen:
						case <-time.After(3 * time.Second):
							return
						}
						if tc.name == "ocr error after heartbeat" {
							_, _ = io.WriteString(w, `{"error":{"message":"private"}}`)
							return
						}
					}
					_, _ = io.WriteString(w, want)
					return
				}
				w.Header().Set("Content-Type", "audio/wav")
				_, _ = io.WriteString(w, "audio")
				w.(http.Flusher).Flush()
				if tc.truncate {
					panic(http.ErrAbortHandler)
				}
			}))
			defer up.Close()
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			price := 1.0
			group := &service.Group{ID: 36, Platform: tc.platform, Status: service.StatusActive, Hydrated: true, RateMultiplier: 2, AudioTTSPricePerMillionChars: &price}
			group.AudioSTTPricePerHour, group.OCRPricePer1kPages = &price, &price
			if tc.unset {
				group.AudioTTSPricePerMillionChars = nil
			}
			if tc.denied {
				group.ModelAllowlist = service.GroupModelAllowlist{Enabled: true, Models: []string{"unrelated"}}
			}
			a := service.Account{ID: 1, Name: "fixture", Platform: service.PlatformDeepseek, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{36}, Credentials: map[string]any{"base_url": up.URL, "api_key": "media-test"}}
			repo := openAIImagesFailoverAccountRepo{accounts: []service.Account{a}}
			snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{&a}}, nil, repo, &fakeGroupRepo{group: group}, cfg)
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			transport := &mediaHTTPFixture{client: up.Client()}
			gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, snapshot, nil, service.NewBillingService(cfg, nil), nil, billing, transport, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			t.Cleanup(gateway.CloseOpenAIWSPool)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
			r := gin.New()
			r.Use(middleware.Recovery(), func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 2, GroupID: &group.ID, Group: group, User: &service.User{ID: 5}})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 5})
				c.Next()
			})
			r.POST(tool.Path(), h.DeepSeekMedia(tool))
			site := httptest.NewServer(r)
			defer site.Close()
			var upload io.Reader = strings.NewReader(`{"text":"hi"}`)
			contentType := "application/json"
			if tool != service.DeepSeekTTS {
				var b bytes.Buffer
				m := multipart.NewWriter(&b)
				p, err := m.CreateFormFile("file", "fixture.bin")
				require.NoError(t, err)
				_, err = io.WriteString(p, "sample")
				require.NoError(t, err)
				require.NoError(t, m.Close())
				upload = &b
				contentType = m.FormDataContentType()
			}
			resp, err := site.Client().Post(site.URL+tool.Path(), contentType, upload)
			require.NoError(t, err)
			defer resp.Body.Close()
			if tool == service.DeepSeekOCR {
				var b [1]byte
				_, err := io.ReadFull(resp.Body, b[:])
				require.NoError(t, err)
				require.Equal(t, byte('\n'), b[0])
				close(heartbeatSeen)
			}
			data, err := io.ReadAll(resp.Body)
			require.Equal(t, tc.status, resp.StatusCode, string(data))
			require.Equal(t, tc.calls, transport.calls.Load())
			if tc.name == "ocr error after heartbeat" {
				require.JSONEq(t, `{"error":{"type":"upstream_error","message":"DeepSeek recognition did not complete"}}`, string(data))
			} else if tc.status == 200 {
				require.Equal(t, want, string(data))
			}
			require.Equal(t, tc.truncate, err != nil)
		})
	}
}
