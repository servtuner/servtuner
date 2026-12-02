package prometheus

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// lmcacheCapture is LMCache v0.5.8's /metrics after a shared-prefix run beside
// vLLM v0.34.0 (engine and worker ids replaced).
const lmcacheCapture = "testdata/lmcache-0.5.8-metrics.txt"

// metricNamePattern finds the metric names a query reads: a bare name before
// "{", or the name pattern of a __name__ matcher.
var (
	bareMetricPattern  = regexp.MustCompile(`(lmcache_mp_[a-zA-Z0-9_]+)\{`)
	nameMatcherPattern = regexp.MustCompile(`__name__=~"(lmcache_mp_[a-zA-Z0-9_]+)_\(bucket\|sum\|count\)"`)
)

// TestLMCacheQueriesReadSeriesTheServerExports: every series the lmcache
// catalog reads, and its marker, exists in a live capture, so a renamed metric
// fails here rather than as an empty result in a run.
func TestLMCacheQueriesReadSeriesTheServerExports(t *testing.T) {
	raw, err := os.ReadFile(lmcacheCapture)
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := line
		if cut := strings.IndexAny(line, "{ "); cut >= 0 {
			name = line[:cut]
		}
		exported[name] = true
	}
	catalog, err := CatalogFor(spec.CatalogNameLmcache)
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{catalog.Marker.Query}
	for _, entry := range catalog.Queries {
		queries = append(queries, entry.Query)
	}
	for _, query := range queries {
		var names []string
		for _, match := range bareMetricPattern.FindAllStringSubmatch(query, -1) {
			names = append(names, match[1])
		}
		for _, match := range nameMatcherPattern.FindAllStringSubmatch(query, -1) {
			names = append(names, match[1]+"_bucket", match[1]+"_sum", match[1]+"_count")
		}
		if len(names) == 0 {
			t.Errorf("query reads no lmcache_mp_ series: %s", query)
		}
		for _, name := range names {
			if !exported[name] {
				t.Errorf("%s is not in the v0.5.8 capture (query %s)", name, query)
			}
		}
	}
}

// TestLMCacheSeriesSelectTheTargetAndDropCacheSalt: every query keeps the
// run's selector (job included), and every counter labelled cache_salt sums
// it away.
func TestLMCacheSeriesSelectTheTargetAndDropCacheSalt(t *testing.T) {
	catalog, err := CatalogFor(spec.CatalogNameLmcache)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := catalog.Render(RenderInput{Selectors: testSelectors, StageWindow: time.Minute, Interval: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range rendered {
		blocks := selectorBlocks(query.Query)
		if len(blocks) == 0 {
			t.Errorf("%s has no selector", query.Entry.Name)
		}
		for _, block := range blocks {
			if !strings.Contains(block[1], `job="servtuner-targets"`) {
				t.Errorf("%s: selector {%s} lacks the target job", query.Entry.Name, block[1])
			}
		}
		if strings.Contains(query.Query, "lookup") || strings.Contains(query.Query, "chunks_loaded") {
			if !strings.Contains(query.Query, "sum without (cache_salt)") {
				t.Errorf("%s keeps the cache_salt label: %s", query.Entry.Name, query.Query)
			}
		}
	}
}
