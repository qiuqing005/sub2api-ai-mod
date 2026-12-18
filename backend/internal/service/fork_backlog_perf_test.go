//go:build linux && unit && goexperiment.jsonv2 && backlogperf

package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/ent/migrate"
	"github.com/Wei-Shaw/sub2api/ent/setting"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func backlogBody(kind string) []byte {
	switch kind {
	case "02":
		base := strings.Replace(toolSegmentFixture(0), "gpt-5.1", "gpt-6.3-astra", 1)
		base = strings.Replace(base, `{\"line\":1}`, `{\"line\":9007199254740993,\"file\":\"C:\\\\src\\u4e2d\",\"value\":\"\uD83C\uDF10\"}`, 1)
		const block = 64 << 10
		start := strings.LastIndex(base, `"output":"`) + len(`"output":"`)
		return []byte(base[:start] + strings.Repeat("x", block-1) + "中" + strings.Repeat("y", block-4) +
			`\uD83C\uDF10\\u0041\\\/\u0000\u0008\u000a\u003c\/\u4e2d` +
			backlogCode(segmentZstdWindow) + base[strings.LastIndex(base, `","call_id":"fc_b"`):])
	case "19-envelope":
		return bytes.Replace(antigravityToolBody(2<<20), []byte(`"contents":[`),
			[]byte(`"contents":[{"role":"user","parts":[{"text":"history"}]},{"role":"model","parts":[{"functionCall":{"name":"read","args":{"n":9007199254740993}}}]},`), 1)
	case "19-profile":
		return segmentedTextFixture(512)
	case "03-repeat":
		return segmentedTextFixture(2 << 20)
	default:
		return retryLogBody(2<<20)
	}
}

// Only the injected HTTPUpstream can send an OpenAI request. Replace its
// destination before RoundTrip and prohibit proxies and redirects.
type backlogHTTP struct {
	addr *url.URL
	tr   http.Transport
}

func (u *backlogHTTP) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	if id != newOpenAIResetRetryAccount().ID {
		return nil, fmt.Errorf("account changed on replay: %d", id)
	}
	local := req.Clone(req.Context())
	local.URL, local.Host = u.addr, u.addr.Host
	local.Header.Del("Authorization")
	return u.tr.RoundTrip(local)
}

func (u *backlogHTTP) DoWithTLS(req *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, n)
}

type backlogServer struct {
	mu               sync.Mutex
	kind             string
	attempts, resets int
	wire             []byte
	buf              [32768]byte
}

// The first warmup records a frame for the independent compatibility check.
// Every subsequent HTTP body, including failed attempts, must match exactly.
func (s *backlogServer) check(r *http.Request) error {
	if (r.Header.Get("Content-Encoding") == "zstd") != (s.kind != "19-envelope") || r.ContentLength <= 0 || r.ContentLength > 16<<20 {
		return fmt.Errorf("unexpected encoding or length: %s %d", r.Header.Get("Content-Encoding"), r.ContentLength)
	}
	if s.wire == nil {
		s.wire = make([]byte, r.ContentLength)
		_, err := io.ReadFull(r.Body, s.wire)
		return err
	}
	if int64(len(s.wire)) != r.ContentLength {
		return fmt.Errorf("wire size changed: %d to %d", len(s.wire), r.ContentLength)
	}
	for left := s.wire; len(left) != 0; {
		dst := s.buf[:min(len(left), len(s.buf))]
		if _, err := io.ReadFull(r.Body, dst); err != nil {
			return err
		}
		if !bytes.Equal(dst, left[:len(dst)]) {
			return fmt.Errorf("wire bytes changed")
		}
		left = left[len(dst):]
	}
	return nil
}

func (s *backlogServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(r); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	s.attempts++
	if strings.HasPrefix(s.kind, "03") && s.attempts%2 == 1 {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if conn.(*net.TCPConn).SetLinger(0) == nil && conn.Close() == nil {
			s.resets++
		} else {
			_ = conn.Close()
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, ": heartbeat\n\n")
	w.(http.Flusher).Flush()
	if s.kind == "19-envelope" {
		_, _ = io.WriteString(w, `data: {"response":{"candidates":[{"content":{"parts":[{"text":"recovered"}]}}]}}`+"\n\n"+
			`data: {"response":{"candidates":[{"finishReason":"STOP"}]}}`+"\n\n")
	} else {
		_, _ = io.WriteString(w, openAIResetRetryCompletedStream)
	}
}

type backlogWriter struct {
	gin.ResponseWriter
	rec   *httptest.ResponseRecorder
	start time.Time
	first time.Duration
	held  *runtime.MemStats
}

func (w *backlogWriter) Flush() {
	w.ResponseWriter.Flush()
	if w.first != 0 || !bytes.Contains(w.rec.Body.Bytes(), []byte(`"recovered"`)) {
		return
	}
	w.first = time.Since(w.start)
	if w.held != nil {
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(w.held)
	}
}

func backlogVerify(t *testing.T, kind string, raw, wire []byte) {
	if kind == "19-envelope" {
		env, ok := borrowedEnvelopeFields(raw)
		require.True(t, ok)
		_, ok = borrowedEnvelopeFields(env["request"])
		require.True(t, ok)
		want, err := normalizeAntigravityEnvelope(raw, antigravityIdentityOptions{clean: true, reuse: true}, "-1", false)
		require.NoError(t, err)
		require.True(t, bytes.Equal(wire, want))
		require.Contains(t, gjson.GetBytes(wire, "request.contents").Raw, "9007199254740993")
		return
	}
	publishExtensionUpdates(map[string]string{extSmartResources: "false", extSegmentedZstd: "false", extToolMemory: "false"})
	up := &openAIResetRetryUpstream{responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))}}
	c, _, _, svc := newOpenAIResetRetryForward(t, up, nil)
	MarkOpenAIRequestBodyJSONValidated(c)
	a := newOpenAIResetRetryAccount()
	a.Extra = map[string]any{"codex_request_compression": true}
	fields := ParseOpenAIResponsesIngress(raw)
	_, err := svc.ForwardWithIngress(c.Request.Context(), c, a, raw, nil, &fields)
	require.NoError(t, err)
	got := decodeZstd(t, wire)
	require.True(t, bytes.Equal(decodeZstd(t, up.bodies[0]), got), "different decoded wire")
	if kind == "02" {
		tree, ok := decodeOpenAISegmentCandidate(raw, true)
		require.True(t, ok)
		require.True(t, applyCacheableCodexDefault(tree, "gpt-6.3-astra"))
		view := newOpenAIRequestView(raw)
		seg := view.segmentCacheableBody(tree)
		require.NotNil(t, seg)
		require.Positive(t, seg.sparseEdits)
		require.Equal(t, gjson.GetBytes(raw, "input.1.arguments").String(), gjson.GetBytes(got, "input.2.arguments").String())
	}
}

// service cannot import repository. Exercise the same Ent lookups for a
// direct account without groups, and take the snapshot SQL from its source.
type backlogQueries struct {
	SettingRepository
	client *dbent.Client
	calls  int
}

type backlogAccounts struct {
	AccountRepository
	q *backlogQueries
}

func (q *backlogQueries) GetValue(ctx context.Context, key string) (string, error) {
	q.calls++
	v, err := q.client.Setting.Query().Where(setting.KeyEQ(key)).Only(ctx)
	if err != nil {
		return "", err
	}
	return v.Value, nil
}

func (r backlogAccounts) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.q.calls++
	a, err := r.q.client.Account.Query().Where(account.IDEQ(id)).Only(ctx)
	if err != nil {
		return nil, err
	}
	r.q.calls++
	_, err = r.q.client.AccountGroup.Query().Where(accountgroup.AccountIDIn(id)).
		Order(accountgroup.ByAccountID(), accountgroup.ByPriority()).All(ctx)
	return &Account{ID: a.ID, Platform: a.Platform, Type: a.Type, Credentials: a.Credentials, Extra: a.Extra}, err
}

type backlogSnapshot struct {
	*backlogQueries
	db    *sql.DB
	query string
}

func (s backlogSnapshot) BrowserOperationAccount(ctx context.Context, id int64) (*Account, error) {
	s.calls++
	var enabled bool
	var a Account
	var p Proxy
	var credentials, extra []byte
	err := s.db.QueryRowContext(ctx, s.query, id).Scan(&enabled, &a.ID, &a.Platform, &a.Type,
		&a.ParentAccountID, &a.ProxyID, &p.ID, &p.Protocol, &p.Host, &p.Port, &p.Username, &p.Password, &credentials, &extra)
	if err != nil || !enabled {
		return nil, err
	}
	if err := json.Unmarshal(credentials, &a.Credentials); err != nil {
		return nil, err
	}
	return &a, json.Unmarshal(extra, &a.Extra)
}

func backlogProfile(t *testing.T, snapshot bool) (*BrowserIdentityService, *backlogQueries) {
	socket := os.Getenv("SUB2API_FORK_QA_SOCKET")
	require.Regexp(t, regexp.MustCompile(`^/dev/shm/sub2api-fork-qa\.[a-zA-Z0-9_]{8}$`), socket)
	db, err := sql.Open("postgres", "host="+socket+" user=release_qa dbname=fork_qa sslmode=disable")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	_, err = db.Exec(fmt.Sprintf("CREATE SCHEMA perf_%[1]d; SET search_path TO perf_%[1]d", os.Getpid()))
	require.NoError(t, err)
	driver := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(driver))
	require.NoError(t, migrate.Create(ctx, migrate.NewSchema(driver), []*schema.Table{
		migrate.AccountsTable, migrate.ProxiesTable, migrate.AccountGroupsTable, migrate.GroupsTable, migrate.SettingsTable,
	}, migrate.WithForeignKeys(false)))
	a := newOpenAIResetRetryAccount()
	_, err = db.Exec("SELECT setval(pg_get_serial_sequence('accounts', 'id'), $1, false)", a.ID)
	require.NoError(t, err)
	for _, id := range []int64{a.ID, a.ID + 1} {
		_, err = client.Account.Create().SetPlatform(a.Platform).SetType(a.Type).
			SetName(fmt.Sprint(id)).SetCredentials(map[string]any{"chatgpt_account_id": fmt.Sprint(id)}).
			SetExtra(map[string]any{"browser_id_mode": "auto", "browser_id_gen": 1}).Save(ctx)
		require.NoError(t, err)
	}
	_, err = client.Setting.Create().SetKey(extBrowserIdentity).SetValue("true").Save(ctx)
	require.NoError(t, err)
	q := &backlogQueries{client: client}
	svc := &BrowserIdentityService{settings: q, accounts: backlogAccounts{q: q}}
	if snapshot {
		f, err := parser.ParseFile(token.NewFileSet(), "../repository/browser_identity_snapshot.go", nil, 0)
		require.NoError(t, err)
		var query string
		ast.Inspect(f, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "WITH flag AS") {
				query, err = strconv.Unquote(lit.Value)
			}
			return true
		})
		require.NoError(t, err)
		require.NotEmpty(t, query)
		svc.settings = backlogSnapshot{q, db, query}
	}
	other, err := svc.operationAccount(ctx, a.ID+1)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprint(a.ID+1), other.Credentials["chatgpt_account_id"])
	_, err = db.Exec("UPDATE settings SET value='false'")
	require.NoError(t, err)
	off, err := svc.operationAccount(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, off)
	_, err = db.Exec(`UPDATE settings SET value='true'; UPDATE accounts SET extra='{"browser_id_mode":"auto","browser_id_gen":2}'`)
	require.NoError(t, err)
	return svc, q
}

func TestForkBacklogPerf(t *testing.T) {
	kind, mode := os.Getenv("BACKLOG_KIND"), os.Getenv("BACKLOG_MODE")
	if kind == "" {
		t.Skip("run through ops/bench-backlog-linux.sh")
	}
	require.Equal(t, 2, runtime.GOMAXPROCS(0))
	n, err := strconv.Atoi(os.Getenv("BACKLOG_N"))
	require.NoError(t, err)
	require.Positive(t, n)
	raw := backlogBody(kind)
	require.True(t, json.Valid(raw))
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	prev := auditResources.last.Load()
	defer auditResources.last.Store(prev)
	smart := mode == "reuse" || kind == "01" && mode != "static"
	publishExtensionUpdates(map[string]string{
		extSmartResources: strconv.FormatBool(smart), extToolMemory: strconv.FormatBool(mode == "sparse"),
		extSegmentedZstd: strconv.FormatBool(kind == "02"), extRustCore: "false",
	})
	server := &backlogServer{kind: kind}
	local := httptest.NewServer(server)
	defer local.Close()
	addr, err := url.Parse(local.URL)
	require.NoError(t, err)
	require.True(t, net.ParseIP(addr.Hostname()).IsLoopback())
	up := &backlogHTTP{addr: addr}
	defer up.tr.CloseIdleConnections()
	_, _, _, svc := newOpenAIResetRetryForward(t, up, nil)
	a := newOpenAIResetRetryAccount()
	a.Extra = map[string]any{"codex_request_compression": true}
	ag := &AntigravityGatewayService{settingService: &SettingService{}}
	var profile *BrowserIdentityService
	var q *backlogQueries
	if kind == "19-profile" {
		profile, q = backlogProfile(t, mode == "snapshot")
	}
	var queryTime time.Duration
	run := func(held *runtime.MemStats) (time.Duration, time.Duration) {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		ctx := c.Request.Context()
		w := &backlogWriter{ResponseWriter: c.Writer, rec: rec, held: held}
		c.Writer = w
		p := streamPressure{at: time.Now(), cpu: mode == "fast", memory: mode == "compact", disk: mode == "io_guard", cpuKnown: true, memoryKnown: true, diskKnown: true}
		auditResources.last.Store(&p)
		w.start = time.Now()
		body := make([]byte, c.Request.ContentLength)
		_, err := io.ReadFull(c.Request.Body, body)
		require.NoError(t, err)
		if profile != nil {
			start := time.Now()
			current, err := profile.operationAccount(ctx, a.ID)
			queryTime += time.Since(start)
			require.NoError(t, err)
			require.NotNil(t, current)
			require.Equal(t, a.ID, current.ID)
			require.Equal(t, "8933", current.Credentials["chatgpt_account_id"])
			require.EqualValues(t, 2, browserNumber(current.Extra, "browser_id_gen"))
		}
		if kind == "19-envelope" {
			out, err := normalizeAntigravityEnvelope(body, antigravityIdentityOptions{clean: true, reuse: true}, "-1", mode == "borrow")
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(ctx, "POST", local.URL, bytes.NewReader(out))
			require.NoError(t, err)
			resp, err := up.tr.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, 200, resp.StatusCode)
			_, err = ag.handleGeminiStreamingResponse(c, resp, w.start)
			require.NoError(t, err)
		} else {
			require.True(t, gjson.ValidBytes(body))
			MarkOpenAIRequestBodyJSONValidated(c)
			fields := ParseOpenAIResponsesIngress(body)
			_, err = svc.ForwardWithIngress(ctx, c, a, body, nil, &fields)
			require.NoError(t, err)
		}
		total := time.Since(w.start)
		require.Equal(t, 200, rec.Code)
		require.Positive(t, w.first, "no text flush: %.300s", rec.Body.String())
		if kind == "19-envelope" {
			require.Contains(t, rec.Body.String(), `"STOP"`)
		} else {
			require.Contains(t, rec.Body.String(), `"response.completed"`)
		}
		require.True(t, bytes.Equal(body, raw))
		return w.first, total
	}
	for range 5 {
		run(nil)
	}
	var held, before, after runtime.MemStats
	run(&held)
	server.mu.Lock()
	server.attempts, server.resets = 0, 0
	server.mu.Unlock()
	if q != nil {
		q.calls, queryTime = 0, 0
	}
	base := codexTestBucket(len(raw))
	first, total := make([]time.Duration, n), make([]time.Duration, n)
	cpu := func(r syscall.Rusage) int64 { return r.Utime.Nano() + r.Stime.Nano() }
	var r0, r1 syscall.Rusage
	runtime.GC()
	runtime.ReadMemStats(&before)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &r0))
	start := time.Now()
	for i := range n {
		first[i], total[i] = run(nil)
	}
	wall := time.Since(start)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &r1))
	runtime.ReadMemStats(&after)
	server.mu.Lock()
	defer server.mu.Unlock()
	wantResets, wantReuse, wantSegments, queries := 0, 0, 0, 0
	if strings.HasPrefix(kind, "03") {
		wantResets = n
	}
	if mode == "reuse" && kind != "03-repeat" {
		wantReuse = n
	}
	if mode == "sparse" {
		wantSegments = n
	}
	if q != nil {
		queries = 3
		if mode == "snapshot" {
			queries = 1
		}
		require.Equal(t, queries*n, q.calls)
	}
	end := codexTestBucket(len(raw))
	require.Equal(t, n+wantResets, server.attempts)
	require.Equal(t, wantResets, server.resets)
	require.EqualValues(t, wantReuse, end.Compression.Reused-base.Compression.Reused)
	require.EqualValues(t, wantSegments, end.Segment.Hits-base.Segment.Hits)
	if kind == "01" {
		require.Equal(t, mode, SnapshotCodexOptimizations().Resources.Strategy)
	}
	backlogVerify(t, kind, raw, server.wire)
	out, err := json.Marshal(map[string]any{
		"first": first, "total": total, "wall": wall, "cpu": cpu(r1) - cpu(r0), "rss": r1.Maxrss,
		"held": held.HeapAlloc, "alloc": after.TotalAlloc - before.TotalAlloc, "input": len(raw), "wire": len(server.wire),
		"queries": queries, "query_time": queryTime, "attempts": server.attempts, "reuse": wantReuse, "segments": wantSegments,
	})
	require.NoError(t, err)
	fmt.Printf("BACKLOG %s\n", out)
}
