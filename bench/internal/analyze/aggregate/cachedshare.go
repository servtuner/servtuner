package aggregate

import (
	"cmp"
	"fmt"
	"slices"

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
	// timed are the requests of the none and most groups, for the change's
	// interval, which needs them in send order.
	timed []timedRequest
}

// timedRequest is a request of the none or most group with its send time and
// latencies, for the change's batches.
type timedRequest struct {
	sentAt int64 // unix nanoseconds
	most   bool
	ttft   *float64
	e2e    *float64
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
	timed := timedRequest{sentAt: row.SentAt.UnixNano(), most: share == spec.CachedShareLatencyShareMost}
	if finite(row.E2ESeconds) {
		c.e2e[share] = append(c.e2e[share], row.E2ESeconds)
		timed.e2e = &row.E2ESeconds
	}
	if ttft, ok := TTFT(row); ok {
		c.ttft[share] = append(c.ttft[share], ttft)
		timed.ttft = &ttft
	}
	if share != spec.CachedShareLatencyShareSome {
		c.timed = append(c.timed, timed)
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
func (c *cachedShares) change() *spec.CachedShareChange {
	none, most := spec.CachedShareLatencyShareNone, spec.CachedShareLatencyShareMost
	if c.requests[none] == 0 || c.requests[most] == 0 {
		return nil
	}
	// Send order is schedule order, give or take send lag; the stable sort
	// keeps requests sent in the same nanosecond in record order. It sorts
	// c.timed in place: change runs once, after the stage's last add, and
	// nothing else reads the order.
	slices.SortStableFunc(c.timed, func(a, b timedRequest) int { return cmp.Compare(a.sentAt, b.sentAt) })
	return &spec.CachedShareChange{
		Ttft: groupDifference(c.timed, c.ttft[none], c.ttft[most], func(r timedRequest) *float64 { return r.ttft }),
		E2E:  groupDifference(c.timed, c.e2e[none], c.e2e[most], func(r timedRequest) *float64 { return r.e2e }),
	}
}

// minChangeBatches is the fewest of the MeanBatches batches that must hold
// requests of both groups for the change to have an interval: half of them,
// so the t interval stands on at least 9 degrees of freedom.
const minChangeBatches = MeanBatches / 2

// groupDifference is the mean of with minus the mean of without (seconds),
// with a 95% interval from batch means. Requests in a stage share the
// server's queues, so neighbouring requests move together, and in a
// conversation the cached ones come in runs: an interval that takes the
// requests as independent is too narrow. The requests with the time, in send
// order, are cut into contiguous batches (Batches); the change is taken in
// each batch with both groups, and the interval is a Student t interval over
// those batch changes, centred on the stage's change. Each batch change
// counts the same whatever its groups' balance, which errs wide. It allows
// for neighbouring requests moving together, not for latency that rises
// through the stage while the cached share drifts: the centre then holds
// some of the trend, which the within-batch changes do not, and the schema
// says so. Too few requests, or
// fewer than minChangeBatches batches with both groups, give the reason and
// no number. Samples is the smaller group's size. Nil when either group has
// no request with the time.
func groupDifference(ordered []timedRequest, without, with []float64, timeOf func(timedRequest) *float64) *spec.GroupDifference {
	if len(without) == 0 || len(with) == 0 {
		return nil
	}
	smaller := min(len(without), len(with))
	insufficient := func(reason string) *spec.GroupDifference {
		return &spec.GroupDifference{Samples: smaller, InsufficientSamplesReason: &reason}
	}
	var timed []timedRequest
	for _, request := range ordered {
		if timeOf(request) != nil {
			timed = append(timed, request)
		}
	}
	batches := Batches(timed)
	if batches == nil {
		return insufficient(fmt.Sprintf("%d requests in the two groups; %d are needed for an interval from %d batches", len(timed), MinBatchedItems, MeanBatches))
	}
	var changes []float64
	for _, batch := range batches {
		var withTimes, withoutTimes []float64
		for _, request := range batch {
			if request.most {
				withTimes = append(withTimes, *timeOf(request))
			} else {
				withoutTimes = append(withoutTimes, *timeOf(request))
			}
		}
		if len(withTimes) > 0 && len(withoutTimes) > 0 {
			changes = append(changes, Mean(withTimes)-Mean(withoutTimes))
		}
	}
	if len(changes) < minChangeBatches {
		return insufficient(fmt.Sprintf("%d of the %d batches of requests have both mostly cached requests and misses; %d are needed for an interval", len(changes), MeanBatches, minChangeBatches))
	}
	value := Mean(with) - Mean(without)
	half := THalfWidth(changes)
	low, high := value-half, value+half
	used := len(changes)
	return &spec.GroupDifference{Value: &value, CiLow: &low, CiHigh: &high, Samples: smaller, Batches: &used}
}
