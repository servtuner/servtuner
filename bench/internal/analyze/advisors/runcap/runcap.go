// Package runcap is the running-cap step that vLLM's V1 (max_num_seqs) and
// SGLang's S3 (max_running_requests) share: when requests wait at the cap and
// the KV pool has room, raise the cap, bounded by what the pool could hold.
package runcap

import (
	"fmt"
	"math"

	"github.com/servtuner/servtuner/bench/internal/analyze/derive"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

const (
	// KVTarget is the KV usage the raised cap aims for, short of a full pool:
	// room is left for requests longer than the run's.
	KVTarget = 0.90
	// Step: one recommendation at most doubles the cap, then a run confirms it.
	Step = 2.0
)

// Raise returns the next cap and C_kv, the requests the KV pool would hold at
// KVTarget given running requests at usage (0 to 1). C_kv is +Inf when usage
// is 0. ok is false when the pool could not hold more than cap.
func Raise(cap, running, usage float64) (recommended, ceiling float64, ok bool) {
	ceiling = math.Inf(1)
	if usage > 0 {
		ceiling = math.Floor(KVTarget * running / usage)
	}
	recommended = math.Min(Step*cap, ceiling)
	return recommended, ceiling, recommended > cap
}

// Bound sets the recommendation's range: the current cap as its minimum and,
// when finite, C_kv as its maximum, with a caveat that explains it.
func Bound(recommendation *spec.Recommendation, cap, ceiling, running, usage float64) {
	recommendation.Min = &cap
	if math.IsInf(ceiling, 1) {
		return
	}
	recommendation.Max = &ceiling
	recommendation.Caveats = append(recommendation.Caveats,
		fmt.Sprintf("C_kv %s: the requests the KV cache could hold at %.0f%%, from %s running at %.1f%% usage.",
			derive.FormatNumber(ceiling), 100*KVTarget, derive.FormatNumber(running), 100*usage))
}

// FromOverload marks a recommendation read at a stage the target fell behind
// on: any server queues when it is overloaded, so room in the KV pool is
// weaker evidence there than at a load it kept up with.
func FromOverload(recommendation *spec.Recommendation) {
	recommendation.Confidence = spec.RecommendationConfidenceLow
	recommendation.Caveats = append(recommendation.Caveats,
		"Read at a stage where the server fell behind, so compute may be the limit as well: watch the ITL when you confirm it.")
}
