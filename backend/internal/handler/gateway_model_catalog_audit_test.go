package handler

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func auditModelCatalog(size int) (service.GroupModelCatalog, []string) {
	catalog := service.GroupModelCatalog{}
	ids := make([]string, size)
	platforms := []string{service.PlatformAnthropic, service.PlatformGemini}
	for i := range ids {
		ids[i] = fmt.Sprintf("model-%04d", i)
		p := platforms[i%len(platforms)]
		catalog[p] = append(catalog[p], ids[i])
	}
	return catalog, ids
}

func BenchmarkMixedCatalogListing(b *testing.B) {
	for _, size := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			catalog, ids := auditModelCatalog(size)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if len(mixedModelListItems(catalog, ids)) != size {
					b.Fatal("incomplete catalog")
				}
			}
		})
	}
}

func TestMixedCatalogLiteralListingAllocationGrowth(t *testing.T) {
	catalog, ids := auditModelCatalog(256)
	allocs := testing.AllocsPerRun(3, func() { _ = mixedModelListItems(catalog, ids) })
	require.Less(t, allocs, float64(8*len(ids)), "literal model listing should scale linearly")
}

func TestMixedCatalogOwnersAndPinnedInput(t *testing.T) {
	catalog := service.GroupModelCatalog{
		service.PlatformOpenAI:    {"native"},
		service.PlatformAnthropic: {"CASE", "shared", "long-*-tail", "only"},
		service.PlatformGemini:    {"Shared", "long-gemini-*"},
	}
	ids := []string{"case", "SHARED", "long-gemini-tail", "long-other-tail", "only", "absent"}
	wire, err := json.Marshal(mixedModelListItems(catalog, ids))
	require.NoError(t, err)
	var items []struct {
		ID    string `json:"id"`
		Owner string `json:"owned_by"`
	}
	require.NoError(t, json.Unmarshal(wire, &items))
	want := []string{service.PlatformAnthropic, "sub2api", "sub2api", service.PlatformAnthropic, service.PlatformAnthropic, ""}
	require.Len(t, items, len(ids))
	for i, m := range items {
		require.Equal(t, ids[i], m.ID)
		require.Equal(t, want[i], m.Owner)
	}
	before := slices.Clone(catalog[service.PlatformOpenAI])
	body, err := supplementPinnedMixedModels([]byte(`{"data":[{"id":"native","source":"pinned"}]}`), catalog, nil,
		func(id string) bool { return id == "only" })
	require.NoError(t, err)
	require.Equal(t, before, catalog[service.PlatformOpenAI])
	var got struct {
		Data []struct {
			ID     string `json:"id"`
			Source string `json:"source"`
			Owner  string `json:"owned_by"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got.Data, 2)
	require.Equal(t, "native", got.Data[0].ID)
	require.Equal(t, "pinned", got.Data[0].Source)
	require.Equal(t, "only", got.Data[1].ID)
	require.Equal(t, service.PlatformAnthropic, got.Data[1].Owner)
}
