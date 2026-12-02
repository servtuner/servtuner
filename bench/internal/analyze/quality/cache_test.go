package quality

import (
	"strings"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// prefixStages builds 60s stages back to back whose prefix-cache hit share is
// shares[i], with 1000 prompt tokens looked up per stage, and their counters
// sampled every 5s.
func prefixStages(shares ...float64) (RunInput, []spec.StageQuality) {
	var hits, queries []input.Sample
	var stages []StageInput
	var qualities []spec.StageQuality
	hitTotal, queryTotal := 0.0, 0.0
	for index, share := range shares {
		start := testStart.Add(time.Duration(index) * time.Minute)
		stages = append(stages, StageInput{Stage: input.Stage{Index: index, OfferedRPS: 10, Start: start, End: start.Add(time.Minute)}})
		qualities = append(qualities, spec.StageQuality{StageIndex: index, IsValid: true})
		for second := 0; second < 60; second += 5 {
			at := start.Add(time.Duration(second) * time.Second)
			hits = append(hits, input.Sample{At: at, Value: hitTotal})
			queries = append(queries, input.Sample{At: at, Value: queryTotal})
			hitTotal += share * 1000 / 12
			queryTotal += 1000.0 / 12
		}
	}
	end := testStart.Add(time.Duration(len(shares)) * time.Minute)
	hits = append(hits, input.Sample{At: end, Value: hitTotal})
	queries = append(queries, input.Sample{At: end, Value: queryTotal})
	return RunInput{
		Stages: stages, SharedPrefix: true,
		Series: input.MapSignals{input.PrefixCacheHits: hits, input.PrefixCacheQueries: queries},
	}, qualities
}

// TestAFillingCacheIsFlagged: a first stage that hits far less than the later
// ones met a cache that was still filling.
func TestAFillingCacheIsFlagged(t *testing.T) {
	in, stages := prefixStages(0.10, 0.55, 0.60, 0.58)
	issue, filling, err := cacheSteadyIssue(in, stages)
	if err != nil || !filling || issue.Code != spec.QualityIssueCodeCacheNotSteady {
		t.Fatalf("issue %+v, filling %v, err %v", issue, filling, err)
	}
	if !strings.Contains(issue.Message, "stage 0 hit 10%") || !strings.Contains(issue.Message, "later stages 58% (median)") {
		t.Errorf("message %q", issue.Message)
	}
}

// TestASteadyCacheIsNotFlagged: shares within the margin, a cache that loses
// hits at higher rates, too few stages, no shared prefix, no counters, or an
// unusable first stage.
func TestASteadyCacheIsNotFlagged(t *testing.T) {
	steady, steadyStages := prefixStages(0.50, 0.55, 0.60)
	falling, fallingStages := prefixStages(0.60, 0.40, 0.30)
	single, singleStages := prefixStages(0.10)
	noPrefix, noPrefixStages := prefixStages(0.10, 0.60, 0.60)
	noPrefix.SharedPrefix = false
	noCounters, noCountersStages := prefixStages(0.10, 0.60, 0.60)
	noCounters.Series = input.NoSignals{}
	cold, coldStages := prefixStages(0.10, 0.60, 0.60)
	coldStages[0].IsValid = false // the cold stage is unusable anyway, and the usable ones agree
	for name, testCase := range map[string]struct {
		in     RunInput
		stages []spec.StageQuality
	}{
		"within the margin":       {steady, steadyStages},
		"hits fall with the rate": {falling, fallingStages},
		"one stage":               {single, singleStages},
		"no shared prefix":        {noPrefix, noPrefixStages},
		"no prefix counters":      {noCounters, noCountersStages},
		"first stage unusable":    {cold, coldStages},
	} {
		if issue, filling, err := cacheSteadyIssue(testCase.in, testCase.stages); err != nil || filling {
			t.Errorf("%s: flagged %+v (err %v)", name, issue, err)
		}
	}
}
