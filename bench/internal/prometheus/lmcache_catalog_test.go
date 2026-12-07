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

// lmcacheStorageCapture is the same server's /metrics after a run whose memory
// tier was too small for its prompts and spilled to a filesystem storage tier:
// the storage tier's series and the memory tier's failure counters, which the
// first capture never fired.
const lmcacheStorageCapture = "testdata/lmcache-0.5.8-metrics-l2.txt"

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
	exported := exportedSeries(t, lmcacheCapture)
	for name, salted := range exportedSeries(t, lmcacheStorageCapture) {
		exported[name] = exported[name] || salted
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
			if _, ok := exported[name]; !ok {
				t.Errorf("%s is not in the v0.5.8 captures (query %s)", name, query)
			}
		}
	}
}

// exportedSeries reads a /metrics capture: every series name, and whether any
// of its samples carries a cache_salt label.
func exportedSeries(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	salted := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := line
		if cut := strings.IndexAny(line, "{ "); cut >= 0 {
			name = line[:cut]
		}
		salted[name] = salted[name] || strings.Contains(line, `cache_salt="`)
	}
	return salted
}

// TestLMCacheSeriesSelectTheTargetAndDropCacheSalt: every query keeps the
// run's selector (job included), and every query on a series the capture shows
// with a cache_salt label sums it away.
func TestLMCacheSeriesSelectTheTargetAndDropCacheSalt(t *testing.T) {
	salted := exportedSeries(t, lmcacheCapture)
	for name, isSalted := range exportedSeries(t, lmcacheStorageCapture) {
		salted[name] = salted[name] || isSalted
	}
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
		for _, match := range bareMetricPattern.FindAllStringSubmatch(query.Query, -1) {
			if salted[match[1]] && !strings.Contains(query.Query, "sum without (cache_salt)") {
				t.Errorf("%s keeps the cache_salt label of %s: %s", query.Entry.Name, match[1], query.Query)
			}
		}
	}
}

// TestLMCacheEntriesThatMustExistAreExportedIdle: an idle server, before any
// store, exports the marker and every entry not marked may_be_empty, so a run
// against an idle LMCache does not count them as gaps.
func TestLMCacheEntriesThatMustExistAreExportedIdle(t *testing.T) {
	idle := exportedSeries(t, "testdata/lmcache-0.5.8-metrics-idle.txt")
	catalog, err := CatalogFor(spec.CatalogNameLmcache)
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{catalog.Marker.Query}
	for _, entry := range catalog.Queries {
		if !entry.MayBeEmpty {
			queries = append(queries, entry.Query)
		}
	}
	for _, query := range queries {
		for _, match := range bareMetricPattern.FindAllStringSubmatch(query, -1) {
			if _, ok := idle[match[1]]; !ok {
				t.Errorf("%s is not exported by an idle server; mark its entry may_be_empty (query %s)", match[1], query)
			}
		}
	}
}

// TestLMCacheQueriesFindTheServerInEitherLayout: the lmcache catalog selects
// the target's job, namespace and pod only, never a container or port, so the
// series of a server in vLLM's container and in a sidecar (container
// "lmcache", scraped from its own port) are the same series to it, and it
// never sums or groups by container, which would split them.
func TestLMCacheQueriesFindTheServerInEitherLayout(t *testing.T) {
	catalog, err := CatalogFor(spec.CatalogNameLmcache)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := catalog.Render(renderInputFor(catalog, 5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{catalog.Marker.Query}
	for _, query := range rendered {
		queries = append(queries, query.Query)
		queries = append(queries, query.Alternates...)
	}
	for _, query := range queries {
		for _, label := range []string{"container", "endpoint", "instance"} {
			if regexp.MustCompile(`\b` + label + `\b`).MatchString(query) {
				t.Errorf("query names %s, which differs between the layouts: %s", label, query)
			}
		}
	}
}
