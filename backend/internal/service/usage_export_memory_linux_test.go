//go:build unit && linux

package service

import (
	"context"
	"encoding/base64"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type exportProfileReader struct {
	rng    *rand.Rand
	rows   int
	active uint64
}

const exportProfileRows = 40000

func (r *exportProfileReader) ListWithFilters(_ context.Context, p pagination.PaginationParams, _ usagestats.UsageLogFilters) ([]UsageLog, *pagination.PaginationResult, error) {
	if r.rows == exportProfileRows-p.PageSize {
		// Sample while the writer still owns the archive, before DB materialization.
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		r.active = m.HeapAlloc
	}
	logs := make([]UsageLog, p.PageSize)
	var sample [256]byte
	for i := range logs {
		_, _ = r.rng.Read(sample[:])
		r.rows++
		logs[i] = UsageLog{
			ID: int64(r.rows), Model: "local-test", RequestID: base64.RawStdEncoding.EncodeToString(sample[:]),
			CreatedAt: time.Unix(1700000000+int64(r.rows), 0), TotalCost: 0.0125, InputTokens: 1050,
		}
	}
	pages := 2
	if r.rows >= exportProfileRows {
		pages = 1
	}
	return logs, &pagination.PaginationResult{Pages: pages}, nil
}

func TestUsageExportLinuxProfile(t *testing.T) {
	mode := os.Getenv("SUB2API_EXPORT_PROFILE")
	if mode == "" {
		t.Skip("opt-in Linux export measurements")
	}
	format := os.Getenv("EXPORT_FORMAT")
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	if mode == "disk" {
		publishExtensionUpdates(map[string]string{"usage_export_disk_enabled": "true"})
	}
	repo := newMemoryUsageExportRepo()
	reader := &exportProfileReader{rng: rand.New(rand.NewSource(81))}
	svc := NewUsageExportServiceWithReader(repo, reader, nil)
	defer svc.workerCancel()
	ctx := context.Background()
	job, err := svc.CreateJob(ctx, CreateUsageExportJobInput{Scope: UsageExportScopeAdmin, ActorUserID: 12, Format: format, Locale: "en"})
	require.NoError(t, err)
	var before, after runtime.MemStats
	var startCPU, endCPU syscall.Rusage
	runtime.GC()
	runtime.ReadMemStats(&before)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &startCPU))
	start := time.Now()
	done, err := svc.ProcessNextPendingForTest(ctx)
	elapsed := time.Since(start)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &endCPU))
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.True(t, done)
	out := repo.files[job.ID]
	require.NotNil(t, out)
	require.Equal(t, int64(exportProfileRows), out.Job.ProcessedRows)
	require.Greater(t, len(out.Data), 2<<20)
	require.NotZero(t, reader.active)
	fmt.Printf("export,%s,%s,%d,%.2f,%.2f,%.2f,%.2f,%.3f,%.3f\n", mode, format, reader.rows,
		float64(len(out.Data))/(1<<20), float64(endCPU.Maxrss)/1024, float64(int64(reader.active)-int64(before.HeapAlloc))/(1<<20),
		float64(after.TotalAlloc-before.TotalAlloc)/(1<<20),
		float64(endCPU.Utime.Nano()+endCPU.Stime.Nano()-startCPU.Utime.Nano()-startCPU.Stime.Nano())/1e9,
		elapsed.Seconds())
}
