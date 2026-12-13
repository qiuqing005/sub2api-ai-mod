// Package browserid isolates browser-only auxiliary operations from native API clients.
package browserid

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/imroc/req/v3"
)

type Template struct {
	ID        string `json:"id"`
	Revision  int    `json:"revision"`
	Family    string `json:"family"`
	Status    string `json:"status"`
	UserAgent string `json:"user_agent"`
	Platform  string `json:"platform"`
}

var templates = []Template{
	{"ff120-macos", 1, "firefox", "verified", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:120.0) Gecko/20100101 Firefox/120.0", "macOS"},
	{"ff120-win10", 1, "firefox", "verified", "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:120.0) Gecko/20100101 Firefox/120.0", "Windows"},
	{"chrome120-macos", 1, "chrome", "verified", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36", "macOS"},
	{"chrome120-win11", 1, "chrome", "verified", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36", "Windows"},
}

func Templates() []Template { return append([]Template(nil), templates...) }

func LookupTemplate(id string, revision int) (Template, bool) {
	for _, t := range templates {
		if t.ID == id && t.Revision == revision {
			return t, true
		}
	}
	return Template{}, false
}

func ChooseTemplate(seed string) Template {
	sum := sha256.Sum256([]byte("browser-identity-template:" + seed))
	return templates[int(sum[0])%len(templates)]
}

func Language(id string) (string, bool) {
	switch id {
	case "en-US":
		return "en-US,en;q=0.9", true
	case "en-GB":
		return "en-GB,en;q=0.9", true
	case "zh-CN":
		return "zh-CN,zh;q=0.9,en;q=0.8", true
	case "ja-JP":
		return "ja-JP,ja;q=0.9,en;q=0.8", true
	default:
		return "", false
	}
}

type Identity struct {
	AccountID   int64  `json:"account_id,omitempty"`
	PreAuthID   string `json:"preauth_id,omitempty"`
	Generation  int64  `json:"generation"`
	SubjectHash string `json:"subject_hash"`
	Seed        string `json:"-"`
	TemplateID  string `json:"template_id"`
	Revision    int    `json:"revision"`
	Language    string `json:"language"`
	Fallback    bool   `json:"fallback"`
}

func (id Identity) Scope() string {
	if id.AccountID > 0 {
		return fmt.Sprintf("acct:%d|gen:%d|subj:%s", id.AccountID, id.Generation, id.SubjectHash)
	}
	return "preauth:" + id.PreAuthID
}

func (id Identity) Resolve() (Identity, Template, error) {
	if id.Generation < 1 || (id.AccountID <= 0 && id.PreAuthID == "") {
		return id, Template{}, fmt.Errorf("browser identity scope is missing")
	}
	tpl, ok := LookupTemplate(id.TemplateID, id.Revision)
	if !ok {
		tpl = ChooseTemplate(id.Seed)
		if strings.HasPrefix(id.TemplateID, "ff") {
			tpl = templates[0]
		}
		if strings.HasPrefix(id.TemplateID, "chrome") {
			tpl = templates[2]
		}
		id.Fallback = true
		id.TemplateID, id.Revision = tpl.ID, tpl.Revision
	}
	if _, ok := Language(id.Language); !ok {
		id.Language = "en-US"
		id.Fallback = true
	}
	return id, tpl, nil
}

func Configure(client *req.Client, id Identity, jar http.CookieJar) error {
	return configure(client, id, jar, false)
}

func configure(client *req.Client, id Identity, jar http.CookieJar, nativeAPI bool) error {
	resolved, tpl, err := id.Resolve()
	if err != nil {
		return err
	}
	if tpl.Family == "firefox" {
		client.ImpersonateFirefox()
	} else {
		client.ImpersonateChrome()
	}
	// Impersonate installs navigation headers as well as its transport preset.
	// Keep only immutable identity headers; callers supply the request scenario.
	client.Headers = make(http.Header)
	if nativeAPI {
		client.SetCookieJar(nil)
		return nil
	}
	lang, _ := Language(resolved.Language)
	client.SetCommonHeader("user-agent", tpl.UserAgent).SetCommonHeader("accept-language", lang)
	if tpl.Family == "chrome" {
		client.SetCommonHeader("sec-ch-ua", `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`).
			SetCommonHeader("sec-ch-ua-mobile", "?0").SetCommonHeader("sec-ch-ua-platform", fmt.Sprintf("%q", tpl.Platform))
	}
	client.SetCookieJar(jar)
	client.OnBeforeRequest(func(_ *req.Client, r *req.Request) error {
		if r.Headers == nil {
			r.Headers = make(http.Header)
		}
		for key, values := range client.Headers {
			r.Headers[key] = append([]string(nil), values...)
		}
		ApplyRequestContext(r.Headers, r.Headers.Get("Origin"), r.Headers.Get("Referer"), r.Headers.Get("Accept"), false)
		return nil
	})
	return nil
}

func ApplyOperationHeaders(ctx context.Context, headers http.Header, origin, referer, accept string, navigation bool) {
	if lease := Operation(ctx); lease != nil {
		for key, values := range lease.Client.Headers {
			headers[key] = append([]string(nil), values...)
		}
		ApplyRequestContext(headers, origin, referer, accept, navigation)
	}
}

func ApplyRequestContext(h http.Header, origin, referer, accept string, navigation bool) {
	for _, key := range []string{"Origin", "Referer", "Sec-Fetch-User", "Upgrade-Insecure-Requests"} {
		h.Del(key)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	if referer != "" {
		h.Set("Referer", referer)
	}
	if accept == "" {
		accept = "*/*"
	}
	h.Set("Accept", accept)
	h.Set("Sec-Fetch-Site", "same-origin")
	if navigation {
		h.Set("Sec-Fetch-Mode", "navigate")
		h.Set("Sec-Fetch-Dest", "document")
		h.Set("Sec-Fetch-User", "?1")
		h.Set("Upgrade-Insecure-Requests", "1")
	} else {
		h.Set("Sec-Fetch-Mode", "cors")
		h.Set("Sec-Fetch-Dest", "empty")
	}
}

type operationKey struct{}

func WithOperation(ctx context.Context, lease *Lease) context.Context {
	return context.WithValue(ctx, operationKey{}, lease)
}
func Operation(ctx context.Context) *Lease {
	lease, _ := ctx.Value(operationKey{}).(*Lease)
	return lease
}

func Client(ctx context.Context, fallback func(string) (*req.Client, error), proxy string) (*req.Client, error) {
	if lease := Operation(ctx); lease != nil {
		return lease.Client, nil
	}
	return fallback(proxy)
}
