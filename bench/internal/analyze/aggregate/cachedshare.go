package aggregate

import (
	"fmt"

	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// missCachedTokens is the most cached tokens a miss still reports. Every
// prompt of a run starts with the same lead (the chat template and the run's
// salt), and vLLM caches and reports whole 16-token blocks, so a request whose
// prefix was never cached still reports a block or two. 64 is four vLLM blocks,
// well under one 256-token LMCache chunk: real reuse is far above it.
const missCachedTokens = 64

// mostCachedShare is where "some" ends and "most" begins: half the prompt.
// Below it a hit saves less prefill than it leaves; at or above it the prompt
// is mostly loaded, so the groups split requests by whether caching carried
// them.
const mostCachedShare = 0.5

// cachedShares collects TTFT and end-to-end time by how much of each prompt the
// server served from cache (latency_by_cached_share).
type cachedShares struct {
	ttft     map[spec.CachedShareLatencyShare][]float64
	e2e      map[spec.CachedShareLatencyShare][]float64
	requests map[spec.CachedShareLatencyShare]int
	// inputTokens and cachedTokens are each group's totals, for its means.
	inputTokens, cachedTokens map[spec.CachedShareLatencyShare]int64
}

// cachedShareOrder is the order of the groups in analysis.json.
var cachedShareOrder = []spec.CachedShareLatencyShare{spec.CachedShareLatencyShareNone, spec.CachedShareLatencyShareSome, spec.CachedShareLatencyShareMost}

// CachedShareOf groups a request by how much of its prompt was served from
// cache: none up to missCachedTokens, then by share of the prompt. It reports
// false when the server did not say (no cached_input_tokens, or no input
// tokens to share).
func CachedShareOf(row engine.RequestRow) (spec.CachedShareLatencyShare, bool) {
	if row.CachedInputTokens == nil || row.InputTokens == nil || *row.InputTokens <= 0 {
		return "", false
	}
	switch share := float64(*row.CachedInputTokens) / float64(*row.InputTokens); {
	case *row.CachedInputTokens <= missCachedTokens:
		return spec.CachedShareLatencyShareNone, true
	case share < mostCachedShare:
		return spec.CachedShareLatencyShareSome, true
	default:
		return spec.CachedShareLatencyShareMost, true
	}
}

// add records a successful request.
func (c *cachedShares) add(row engine.RequestRow) {
	share, known := CachedShareOf(row)
	if !known {
		return
	}
	if c.requests == nil {
		c.ttft, c.e2e, c.requests = map[spec.CachedShareLatencyShare][]float64{}, map[spec.CachedShareLatencyShare][]float64{}, map[spec.CachedShareLatencyShare]int{}
		c.inputTokens, c.cachedTokens = map[spec.CachedShareLatencyShare]int64{}, map[spec.CachedShareLatencyShare]int64{}
	}
	c.requests[share]++
	c.inputTokens[share] += *row.InputTokens
	c.cachedTokens[share] += *row.CachedInputTokens
	if finite(row.E2ESeconds) {
		c.e2e[share] = append(c.e2e[share], row.E2ESeconds)
	}
	if ttft, ok := TTFT(row); ok {
		c.ttft[share] = append(c.ttft[share], ttft)
	}
}

// groups summarizes each non-empty group, nil when no request said.
func (c *cachedShares) groups(runID string, stageIndex int) []spec.CachedShareLatency {
	if c.requests == nil {
		return nil
	}
	var groups []spec.CachedShareLatency
	for _, share := range cachedShareOrder {
		if c.requests[share] == 0 {
			continue
		}
		label := func(metric string) string { return fmt.Sprintf("stage-%d/cached-%s/%s", stageIndex, share, metric) }
		groups = append(groups, spec.CachedShareLatency{
			Share: share, Requests: c.requests[share],
			MeanInputTokens:       float64(c.inputTokens[share]) / float64(c.requests[share]),
			MeanCachedInputTokens: float64(c.cachedTokens[share]) / float64(c.requests[share]),
			Ttft:                  Summarize(runID, label("ttft"), c.ttft[share]),
			E2E:                   Summarize(runID, label("e2e"), c.e2e[share]),
		})
	}
	return groups
}

// change is how much faster the mostly cached requests were than the misses,
// for TTFT and end-to-end time, nil unless the stage has both groups.
func (c *cachedShares) change(runID string, stageIndex int) *spec.CachedShareChange {
	none, most := spec.CachedShareLatencyShareNone, spec.CachedShareLatencyShareMost
	if c.requests[none] == 0 || c.requests[most] == 0 {
		return nil
	}
	label := func(metric string) string { return fmt.Sprintf("stage-%d/cached-change/%s", stageIndex, metric) }
	return &spec.CachedShareChange{
		Ttft: MeanDifference(runID, label("ttft"), c.ttft[none], c.ttft[most]),
		E2E:  MeanDifference(runID, label("e2e"), c.e2e[none], c.e2e[most]),
	}
}
