package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCacheWriteExplicitFieldPrecedesAliases(t *testing.T) {
	for _, node := range []string{"input_tokens_details", "prompt_tokens_details"} {
		for _, tc := range []struct {
			field string
			want  int
		}{
			{``, 4},
			{`"cache_write_tokens":null,`, 0},
			{`"cache_write_tokens":-2,`, 0},
			{`"cache_write_tokens":0,`, 0},
			{`"cache_write_tokens":"7",`, 7},
			{`"cache_write_tokens":9,`, 9},
		} {
			usage := gjson.Parse(`{"` + node + `":{` + tc.field + `"cache_creation_tokens":4},"cache_creation_input_tokens":11}`)
			total, _ := ParseCacheWrites(usage)
			require.Equal(t, tc.want, total, usage.Raw)
			require.Equal(t, tc.want, CacheWriteAlias(usage), usage.Raw)
		}
	}
}

func TestCacheWriteNullPlaceholderByProtocol(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   int
	}{
		{`"input_tokens":20`, 4},
		{`"prompt_tokens":20`, 0},
		{`"prompt_tokens":20,"input_tokens":20`, 0},
	} {
		raw := `{` + tc.fields + `,"prompt_tokens_details":{"cache_write_tokens":null,"cache_creation_tokens":4}}`
		actual, _ := ParseCacheWrites(gjson.Parse(raw))
		require.Equal(t, tc.want, actual, raw)
	}
}
