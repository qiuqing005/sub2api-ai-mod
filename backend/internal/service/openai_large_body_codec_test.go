//go:build unit

package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestLargeResponsesRequestWireParity(t *testing.T) {
	large := strings.Repeat(`a<&>\n\"`, 145000)
	original := []byte(`{"pad":"` + large + `","html":"<&>","n":9007199254740993,"exp":1.50e+34,"dup":1,"dup":2,"nested":[null,true,{"n":-0}],"sig":"\u2028\u2029"}`)
	var reference map[string]any
	if err := decodeOpenAIJSONUseNumber(original, &reference); err != nil {
		t.Fatal(err)
	}
	decoded, err := getOpenAIRequestBodyMap(nil, original)
	if err != nil || !reflect.DeepEqual(reference, decoded) {
		t.Fatal("large request lost number precision, escaping, or duplicate-field behavior", err)
	}
	if _, err := getOpenAIRequestBodyMap(nil, append(bytes.Clone(original), []byte(` {}`)...)); err == nil {
		t.Fatal("accepted a trailing JSON document")
	}
	want, err := marshalOpenAIUpstreamJSON(reference)
	if err != nil {
		t.Fatal(err)
	}
	out, err := marshalOpenAIRequestBody(decoded, len(original))
	if err != nil || !bytes.Equal(out, want) || !bytes.Contains(out, []byte(`"<&>"`)) {
		t.Fatal("large-request wire image changed", err)
	}
	decoded["n"] = json.Number("bogus")
	if _, err := marshalOpenAIRequestBody(decoded, len(original)); err == nil {
		t.Fatal("accepted an invalid number")
	}
}

func TestGuardianCheckDoesNotCopyInactiveRequest(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	body := []byte(`{"input":"` + strings.Repeat("a", 1<<20) + `"}`)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	result := testing.AllocsPerRun(5, func() {
		got := applyCodexGuardianCreditsRequested(c, account, "https://api.openai.com/v1/responses", body)
		if len(got) != len(body) || &got[0] != &body[0] {
			t.Fatal("inactive request changed")
		}
	})
	if result != 0 {
		t.Fatalf("inactive request allocated %.0f times", result)
	}
}

func TestLargeOAuthForwardHistoryWire(t *testing.T) {
	long := strings.Repeat("long text ", 110000)
	prefix := `{"model":"gpt-5.4","instructions":"keep","stream":true,"store":false,"input":[`
	plain := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + long + `"}]}`
	_, wire := oauthSpeedFixture(1, 4)
	cases := []struct{ name, history string }{
		{"unchanged", plain},
		{"tools", plain + `,{"type":"function_call","name":"lookup","call_id":"call_a","arguments":"{\"n\":3}"},{"type":"function_call_output","call_id":"call_a","output":"result"},{"type":"item_reference","id":"call_a"}`},
		{"promote", `{"type":"message","role":"system","content":"system directions"},` + plain},
		{"duplicate", strings.Replace(plain, `"text":"`, `"text":"overridden","text":"`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(prefix + tc.history + `]}`)
			_, actual, _ := runOAuthSpeedFixture(t, false, body, wire)
			// The short twin uses the existing small-body implementation. Expand
			// its one marker after normalization to compare every outgoing field.
			short := bytes.ReplaceAll(body, []byte(long), []byte("SHORT_CONTENT_MARKER"))
			_, ref, _ := runOAuthSpeedFixture(t, false, short, wire)
			ref = bytes.ReplaceAll(ref, []byte("SHORT_CONTENT_MARKER"), []byte(long))
			var got, want map[string]any
			if decodeOpenAIJSONUseNumber(actual, &got) != nil || decodeOpenAIJSONUseNumber(ref, &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("large request differs from the reference upstream request")
			}
			if tc.name == "duplicate" && bytes.Contains(actual, []byte(`overridden`)) {
				t.Fatal("forwarded shadowed duplicate field")
			}
		})
	}
}

func TestLargeOAuthEscapesAndRetry(t *testing.T) {
	marker := strings.Repeat("a<\u6d4b> \"\\\n", 160000)
	encoded, _ := json.Marshal(marker)
	body := append([]byte(`{"model":"gpt-5.4","stream":true,"store":false,"instructions":"retain","input":[{"type":"reasoning","encrypted_content":"invalid","summary":[{"type":"summary_text","text":"retain summary"}]},{"role":"user","content":[{"type":"input_text","text":`), encoded...)
	body = append(body, `,"nonce":9007199254740993}]}]}`...)
	_, wire := oauthSpeedFixture(1, 4)
	up := &httpUpstreamRecorder{responses: []*http.Response{
		{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","message":"bad encrypted content"}}`))},
		{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))},
	}}
	svc := newOpenAIImageGenerationControlTestService(up)
	f := oauthLoadCase{body, wire, []byte(`"delta":"visible"`), 64, 8192, 64}
	account := &Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "local-fixture"}}
	if _, err := f.measure(gin.New(), svc, account); err != nil || len(up.bodies) != 2 {
		t.Fatalf("retry did not complete: %v attempts=%d", err, len(up.bodies))
	}
	for i, req := range up.bodies {
		if gjson.GetBytes(req, "input.1.content.0.text").String() != marker ||
			gjson.GetBytes(req, "input.1.content.0.nonce").Raw != "9007199254740993" ||
			gjson.GetBytes(req, "input.0.summary.0.text").String() != "retain summary" ||
			gjson.GetBytes(req, "input.0.encrypted_content").Exists() != (i == 0) {
			t.Fatalf("retry changed unrelated context on attempt %d", i+1)
		}
	}
}
