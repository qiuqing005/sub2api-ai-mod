//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type reportPlanRecorder struct {
	*sql.Conn
	queries []struct {
		sql  string
		args []any
	}
}

func (r *reportPlanRecorder) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if strings.Contains(q, "FROM usage_logs") {
		r.queries = append(r.queries, struct {
			sql  string
			args []any
		}{q, args})
	}
	return r.Conn.QueryContext(ctx, q, args...)
}

type reportPlanNode struct {
	Node     string           `json:"Node Type"`
	Index    string           `json:"Index Name"`
	Fetches  int              `json:"Heap Fetches"`
	Hit      int              `json:"Local Hit Blocks"`
	Read     int              `json:"Local Read Blocks"`
	Children []reportPlanNode `json:"Plans"`
}

func (p reportPlanNode) scan(name string) (int, bool) {
	if p.Index == name && p.Node == "Index Only Scan" {
		return p.Fetches, true
	}
	for _, c := range p.Children {
		if n, ok := c.scan(name); ok {
			return n, true
		}
	}
	return 0, false
}

func testForkReportPlans(t *testing.T, ctx context.Context, db *sql.DB) {
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	exec := func(q string) { t.Helper(); _, e := conn.ExecContext(ctx, q); require.NoError(t, e) }
	exec(`CREATE TEMP TABLE usage_logs (LIKE public.usage_logs INCLUDING ALL)`)
	// Remove only this fixture's copies of the two new indexes for the control
	// run; rebuild them from the actual migrated definitions below.
	var defs []string
	for _, name := range []string{"idx_usage_logs_api_key_created_stats", "idx_usage_logs_user_created_dims"} {
		var def, drop string
		require.NoError(t, conn.QueryRowContext(ctx, `SELECT substring(pg_get_indexdef(i.indexrelid) from ' USING .+$')
			FROM pg_index i WHERE i.indexrelid=('public.'||$1)::regclass AND i.indisvalid AND i.indisready`, name).Scan(&def))
		require.NoError(t, conn.QueryRowContext(ctx, `SELECT format('DROP INDEX pg_temp.%I', c.relname)
			FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
			WHERE i.indrelid='pg_temp.usage_logs'::regclass AND substring(pg_get_indexdef(i.indexrelid) from ' USING .+$')=$1`, def).Scan(&drop))
		exec(drop)
		defs = append(defs, def)
	}
	exec(`INSERT INTO pg_temp.usage_logs(user_id,api_key_id,account_id,group_id,request_id,model,created_at,input_tokens,output_tokens,duration_ms,total_cost,actual_cost)
		SELECT 1+n%64,1+n%128,1,1,'plan-'||n,'test',now()-n*interval '1 minute',42,8,20,0.02,0.01 FROM generate_series(1,100000) n`)
	exec(`VACUUM (ANALYZE) pg_temp.usage_logs`)
	rec := &reportPlanRecorder{Conn: conn}
	r := newUsageLogRepositoryWithSQL(nil, rec)
	_, err = r.GetAPIKeyDashboardStats(ctx, 1)
	require.NoError(t, err)
	_, err = r.GetUserDashboardStats(ctx, 1)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rec.queries), 7)
	plans := func() []reportPlanNode {
		var ps []reportPlanNode
		for _, query := range rec.queries {
			var b []byte
			require.NoError(t, conn.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query.sql, query.args...).Scan(&b))
			var plan []struct{ Plan reportPlanNode }
			require.NoError(t, json.Unmarshal(b, &plan))
			ps = append(ps, plan[0].Plan)
		}
		return ps
	}
	before := plans()
	exec(`CREATE INDEX qa_key_cover ON pg_temp.usage_logs` + defs[0])
	exec(`CREATE INDEX qa_user_cover ON pg_temp.usage_logs` + defs[1])
	after := plans()
	for _, name := range []string{"qa_key_cover", "qa_user_cover"} {
		var size int64
		require.NoError(t, conn.QueryRowContext(ctx, `SELECT pg_relation_size($1::regclass)`, "pg_temp."+name).Scan(&size))
		used, fewer := 0, 0
		for i, p := range after {
			if fetches, ok := p.scan(name); ok {
				used++
				b, a := before[i].Hit+before[i].Read, p.Hit+p.Read
				if a < b {
					fewer++
				}
				t.Logf("%s query=%d local blocks %d -> %d; heap fetches=%d", name, i, b, a, fetches)
				require.Zero(t, fetches, "vacuumed static fixture")
			}
		}
		t.Logf("%s size=%d bytes; chosen for %d/%d reads", name, size, used, len(after))
		require.Positive(t, fewer)
	}
}
