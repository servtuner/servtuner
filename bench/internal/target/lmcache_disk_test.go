package target

import (
	"math"
	"strings"
	"testing"
)

func TestLMCacheDiskAdapterArg(t *testing.T) {
	got, err := LMCacheDiskAdapterArg("/var/cache/lmcache/", 2.5)
	want := `--l2-adapter={"type":"fs_native","base_path":"/var/cache/lmcache","max_capacity_gb":2.5,` +
		`"eviction":{"eviction_policy":"LRU","trigger_watermark":0.8,"eviction_ratio":0.2}}`
	if err != nil || got != want {
		t.Fatalf("LMCacheDiskAdapterArg = %s, %v; want %s", got, err, want)
	}
	for _, bad := range []struct {
		dir  string
		size float64
		want string
	}{
		{"relative/dir", 1, "not an absolute path"},
		{"/d", 0, "not a size"},
		{"/d", -1, "not a size"},
		{"/d", math.NaN(), "not a size"},
		{"/d", math.Inf(1), "not a size"},
		{"/d", MaxLMCacheDiskTierGB + 1, "at most 4096"},
	} {
		if _, err := LMCacheDiskAdapterArg(bad.dir, bad.size); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("LMCacheDiskAdapterArg(%q, %v) = %v, want %q", bad.dir, bad.size, err, bad.want)
		}
	}
}
