package quality

// The steady-state check for prefix caches. A shared-prefix workload is
// measured at steady state only when the cache already holds what it will hold:
// with an LRU cache and a fixed prefix pool, the hit share depends on the pool
// against the cache, not on the request rate, so every stage of a rate ladder
// should hit about the same share. A first stage that hits far less than the
// later ones met a cache that was still filling, and the stages then measured
// different systems: the run's latency curve mixes a cold cache with a warm one.

import (
	"fmt"
	"slices"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// CacheTrendMargin is how far, in hit share (0 to 1), the first usable stage
// may trail the median of the later ones before the cache counts as still
// filling. Wide on purpose: concurrent requests on one cold prefix and stage
// boundaries move the share by a few points, a filling cache by tens.
const CacheTrendMargin = 0.15

// cacheSteadyIssue checks a shared-prefix run's prefix-cache hit share across
// its usable stages. It needs the prefix counters and at least two usable
// stages that looked tokens up; otherwise it has no evidence and says nothing.
func cacheSteadyIssue(in RunInput, stages []spec.StageQuality) (spec.QualityIssue, bool, error) {
	if !in.SharedPrefix || in.Series == nil {
		return spec.QualityIssue{}, false, nil
	}
	hits, foundHits, err := in.Series.Signal(input.PrefixCacheHits)
	if err != nil || !foundHits {
		return spec.QualityIssue{}, false, err
	}
	queries, foundQueries, err := in.Series.Signal(input.PrefixCacheQueries)
	if err != nil || !foundQueries {
		return spec.QualityIssue{}, false, err
	}
	type stageShare struct {
		index int
		share float64
	}
	var shares []stageShare
	for i, stage := range in.Stages {
		if i >= len(stages) || !stages[i].IsValid {
			continue
		}
		window := stage.Stage
		hit, hasHit := aggregate.CounterIncrease(hits, window.Start, window.End)
		asked, hasAsked := aggregate.CounterIncrease(queries, window.Start, window.End)
		if !hasHit || !hasAsked || asked <= 0 {
			continue
		}
		shares = append(shares, stageShare{index: window.Index, share: hit / asked})
	}
	if len(shares) < 2 {
		return spec.QualityIssue{}, false, nil
	}
	later := make([]float64, 0, len(shares)-1)
	for _, share := range shares[1:] {
		later = append(later, share.share)
	}
	slices.Sort(later)
	median := later[len(later)/2]
	if len(later)%2 == 0 {
		median = (later[len(later)/2-1] + later[len(later)/2]) / 2
	}
	first := shares[0]
	if median-first.share <= CacheTrendMargin {
		return spec.QualityIssue{}, false, nil
	}
	return spec.QualityIssue{
		Code: spec.QualityIssueCodeCacheNotSteady,
		Message: fmt.Sprintf("the prefix cache was still filling: stage %d hit %.0f%% of prompt tokens, the later stages %.0f%% (median), "+
			"so the stages measured different caches and the run is excluded from experiment comparisons; "+
			"send every shared prefix once before the first stage, or lengthen the warmup", first.index, 100*first.share, 100*median),
	}, true, nil
}
