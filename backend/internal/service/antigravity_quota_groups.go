package service

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

func antigravityQuotaWindowDuration(window string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h", "five-hour", "five_hour":
		return 5 * time.Hour
	case "weekly", "week":
		return 7 * 24 * time.Hour
	case "daily", "day":
		return 24 * time.Hour
	default:
		return 0
	}
}

func buildAntigravityQuotaGroups(summary *antigravity.QuotaSummaryResponse, catalog *antigravity.FetchAvailableModelsResponse) []*AntigravityQuotaGroup {
	if summary == nil {
		return nil
	}
	var groups []*AntigravityQuotaGroup
	for i, source := range summary.Groups {
		group := &AntigravityQuotaGroup{ID: fmt.Sprintf("group-%d", i), DisplayName: strings.TrimSpace(source.DisplayName), Description: source.Description}
		if group.DisplayName == "" {
			group.DisplayName = fmt.Sprintf("Quota %d", i+1)
		}
		for j, sourceBucket := range source.Buckets {
			if sourceBucket.Unknown || !finiteQuotaNumber(sourceBucket.RemainingFraction) || sourceBucket.RemainingFraction < 0 || sourceBucket.RemainingFraction > 1 {
				continue
			}
			bucket := &AntigravityQuotaBucket{
				ID: sourceBucket.BucketID, DisplayName: sourceBucket.DisplayName, Window: strings.ToLower(strings.TrimSpace(sourceBucket.Window)),
				UsageProgress: UsageProgress{Utilization: (1 - sourceBucket.RemainingFraction) * 100},
			}
			if prefix, _, ok := strings.Cut(sourceBucket.BucketID, "-"); ok && prefix != "" && strings.HasPrefix(group.ID, "group-") {
				group.ID = strings.TrimSuffix(sourceBucket.BucketID, "-"+sourceBucket.Window)
			}
			if bucket.ID == "" {
				bucket.ID = fmt.Sprintf("bucket-%d", j)
			}
			if bucket.DisplayName == "" {
				bucket.DisplayName = bucket.Window
			}
			if reset, err := time.Parse(time.RFC3339, sourceBucket.ResetTime); err == nil {
				bucket.ResetsAt = &reset
				bucket.RemainingSeconds = int(time.Until(reset).Seconds())
			}
			group.Buckets = append(group.Buckets, bucket)
		}
		sort.SliceStable(group.Buckets, func(i, j int) bool {
			a, b := antigravityQuotaWindowDuration(group.Buckets[i].Window), antigravityQuotaWindowDuration(group.Buckets[j].Window)
			if a == 0 {
				return false
			}
			if b == 0 {
				return true
			}
			return a < b
		})
		if len(group.Buckets) > 0 {
			groups = append(groups, group)
		}
	}
	// The summary's explicit model membership, not equal percentages/reset times,
	// determines cost aggregation. Ambiguous or incomplete membership yields no estimate.
	owners := map[string][]int{}
	for i, group := range groups {
		group.Models = antigravityQuotaGroupModels(group.Description, catalog)
		for _, model := range group.Models {
			owners[model] = append(owners[model], i)
		}
	}
	for _, indices := range owners {
		if len(indices) > 1 {
			for _, index := range indices {
				groups[index].Models = nil
			}
		}
	}
	return groups
}

func normalizedQuotaModel(value string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

func antigravityQuotaGroupModels(description string, catalog *antigravity.FetchAvailableModelsResponse) []string {
	const prefix = "models within this group:"
	description = strings.TrimSpace(description)
	if catalog == nil || !strings.HasPrefix(strings.ToLower(description), prefix) {
		return nil
	}
	models := map[string]bool{}
	for _, name := range strings.Split(description[len(prefix):], ",") {
		name = normalizedQuotaModel(name)
		if name == "" {
			continue
		}
		found := false
		for id, detail := range catalog.Models {
			modelID, displayName := normalizedQuotaModel(id), normalizedQuotaModel(detail.DisplayName)
			if modelID == name || displayName == name || strings.HasPrefix(modelID, name+" ") || strings.HasPrefix(displayName, name+" ") {
				models[id], found = true, true
			}
		}
		if !found {
			return nil
		}
	}
	for oldID, replacement := range catalog.DeprecatedModelIDs {
		if models[replacement.NewModelID] {
			models[oldID] = true
		}
	}
	result := make([]string, 0, len(models))
	for id := range models {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}
