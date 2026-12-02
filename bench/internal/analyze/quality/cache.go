package quality

// The steady-state check for prefix caches. A shared-prefix workload is
// measured at steady state only when the cache already holds what it will hold:
// with an LRU cache and a fixed prefix pool, the hit share depends on the pool
// against the cache, not on the request rate, so every stage of a rate ladder
// should hit about the same share. Leading stages that hit far less than the
// later ones met a cache that was still filling: they measured a different
// system, so they are excluded, as a stage after a configuration change is.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// CacheTrendMargin is how far, in hit share (0 to 1), a leading stage may
// trail the median of the later stages before the cache counts as still
// filling in it. Wide on purpose: concurrent requests on one cold prefix and
// stage boundaries move the share by a few points, a filling cache by tens.
const CacheTrendMargin = 0.15

// minSteadyStages is how many stages must remain after the filling ones for the
// run to stay in comparisons: one stage is no curve.
const minSteadyStages = 2

type stageShare struct {
	position int // in in.Stages and quality.Stages
	index    int // the stage index
	share    float64
}

// applyCacheSteadiness checks a shared-prefix run's prefix-cache hit share
// (vLLM's prefix-cache counters, or SGLang's cached and prompt tokens) across
// the stages the gate still counts. Leading stages that trail the median of the
// stages after the first by more than CacheTrendMargin are excluded with
// cache_not_steady; when fewer than two counted stages remain, the run is
// excluded from comparisons too. It needs the counters and two counted stages
// that looked tokens up; otherwise it has no evidence and changes nothing.
func applyCacheSteadiness(quality *spec.RunQuality, in RunInput) ([]spec.QualityIssue, error) {
	shares, err := stageShares(quality, in)
	if err != nil || len(shares) < 2 {
		return nil, err
	}
	later := make([]float64, 0, len(shares)-1)
	for _, share := range shares[1:] {
		later = append(later, share.share)
	}
	reference := median(later)
	var filling []stageShare
	for _, share := range shares {
		if reference-share.share <= CacheTrendMargin {
			break
		}
		filling = append(filling, share)
	}
	if len(filling) == 0 {
		return nil, nil
	}
	var names []string
	for _, share := range filling {
		names = append(names, fmt.Sprintf("%d (%.0f%%)", share.index, 100*share.share))
		stage := &quality.Stages[share.position]
		stage.IsExcluded = true
		stage.Issues = append(stage.Issues, spec.QualityIssue{
			Code:    spec.QualityIssueCodeCacheNotSteady,
			Message: fmt.Sprintf("the prefix cache was still filling: %.0f%% of prompt tokens hit, the later stages %.0f%% (median)", 100*share.share, 100*reference),
		})
	}
	message := fmt.Sprintf("the prefix cache was still filling in stages %s, against %.0f%% (median) later, so they are excluded; "+
		"a longer warmup lets every shared prefix reach the cache before the first stage", strings.Join(names, ", "), 100*reference)
	if remaining := len(shares) - len(filling); remaining < minSteadyStages {
		quality.IsExcludedFromComparison = true
		message += fmt.Sprintf("; only %d stage at steady state remains, so the run is excluded from experiment comparisons", remaining)
	}
	return []spec.QualityIssue{{Code: spec.QualityIssueCodeCacheNotSteady, Message: message}}, nil
}

// stageShares is the hit share of every stage the gate still counts that looked
// tokens up, in order. Each window starts one scrape interval in: the counter's
// baseline is the last sample before the stage, which can still hold warmup or
// the previous stage.
func stageShares(quality *spec.RunQuality, in RunInput) ([]stageShare, error) {
	if !in.SharedPrefix || in.Series == nil {
		return nil, nil
	}
	hits, foundHits, err := in.Series.Signal(input.PrefixCacheHits)
	if err != nil || !foundHits {
		return nil, err
	}
	queries, foundQueries, err := in.Series.Signal(input.PrefixCacheQueries)
	if err != nil || !foundQueries {
		return nil, err
	}
	var shares []stageShare
	for position, stage := range in.Stages {
		if position >= len(quality.Stages) || quality.Stages[position].IsExcluded {
			continue
		}
		window := stage.Stage
		start := window.Start.Add(max(stage.Interval.Duration, time.Duration(0)))
		if !start.Before(window.End) {
			start = window.Start
		}
		hit, hasHit := aggregate.CounterIncrease(hits, start, window.End)
		asked, hasAsked := aggregate.CounterIncrease(queries, start, window.End)
		if !hasHit || !hasAsked || asked <= 0 {
			continue
		}
		shares = append(shares, stageShare{position: position, index: window.Index, share: hit / asked})
	}
	return shares, nil
}

func median(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[middle-1] + sorted[middle]) / 2
	}
	return sorted[middle]
}
