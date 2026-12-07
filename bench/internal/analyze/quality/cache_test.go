package quality

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// prefixStages builds 60s stages back to back whose prefix-cache hit share is
// shares[i], with 1000 prompt tokens looked up per stage, and their counters
// sampled every 5s.
func prefixStages(shares ...float64) (RunInput, spec.RunQuality) {
	var hits, queries []input.Sample
	var stages []StageInput
	var qualities []spec.StageQuality
	hitTotal, queryTotal := 0.0, 0.0
	for index, share := range shares {
		start := testStart.Add(time.Duration(index) * time.Minute)
		stages = append(stages, StageInput{
			Stage:    input.Stage{Index: index, OfferedRPS: 10, Start: start, End: start.Add(time.Minute)},
			Interval: aggregate.ScrapeInterval{Duration: 5 * time.Second},
		})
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
		Stages: stages, SteadyCache: true,
		Series: input.MapSignals{input.PrefixCacheHits: hits, input.PrefixCacheQueries: queries},
	}, spec.RunQuality{Stages: qualities}
}

func excludedStages(quality spec.RunQuality) []int {
	var excluded []int
	for _, stage := range quality.Stages {
		if stage.IsExcluded {
			excluded = append(excluded, stage.StageIndex)
		}
	}
	return excluded
}

// TestFillingStagesAreExcluded: leading stages that hit far less than the later
// ones are excluded, with the issue on each and on the run; the run stays in
// comparisons while two steady stages remain.
func TestFillingStagesAreExcluded(t *testing.T) {
	in, quality := prefixStages(0.10, 0.30, 0.58, 0.60, 0.59)
	issues, err := applyCacheSteadiness(&quality, in)
	if err != nil || len(issues) != 1 || issues[0].Code != spec.QualityIssueCodeCacheNotSteady {
		t.Fatalf("issues %+v, err %v", issues, err)
	}
	if got := excludedStages(quality); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("excluded stages %v, want 0 and 1", got)
	}
	if !strings.Contains(issues[0].Message, "stages 0 (10%), 1 (30%), against 59% (median) later") || quality.IsExcludedFromComparison {
		t.Errorf("message %q, excluded from comparison %v", issues[0].Message, quality.IsExcludedFromComparison)
	}
	if !hasCode(quality.Stages[0].Issues, spec.QualityIssueCodeCacheNotSteady) {
		t.Error("the filling stage carries no issue")
	}
}

// TestTooFewSteadyStagesExcludeTheRun: with one steady stage left, the run has
// no curve to compare.
func TestTooFewSteadyStagesExcludeTheRun(t *testing.T) {
	in, quality := prefixStages(0.10, 0.60)
	issues, err := applyCacheSteadiness(&quality, in)
	if err != nil || len(issues) != 1 || !quality.IsExcludedFromComparison || !strings.Contains(issues[0].Message, "only 1 stage at steady state remains") {
		t.Fatalf("issues %+v, excluded %v, err %v", issues, quality.IsExcludedFromComparison, err)
	}
}

// TestAColdStageAfterAnUnusableOneIsNamed: the first counted stage is the one
// checked, with its own index.
func TestAColdStageAfterAnUnusableOneIsNamed(t *testing.T) {
	in, quality := prefixStages(0.05, 0.10, 0.60, 0.60)
	quality.Stages[0].IsExcluded = true // unusable: the gate already left it out
	issues, err := applyCacheSteadiness(&quality, in)
	if err != nil || len(issues) != 1 || !strings.Contains(issues[0].Message, "stages 1 (10%)") {
		t.Fatalf("issues %+v, err %v", issues, err)
	}
}

// TestTheMarginIsInclusive: a stage exactly at the margin is steady, just
// below it is filling (shares chosen so the arithmetic is exact).
func TestTheMarginIsInclusive(t *testing.T) {
	at, atQuality := prefixStages(0.50, 0.75, 0.625, 0.625) // median of later 0.625: trails by 0.125
	if issues, _ := applyCacheSteadiness(&atQuality, at); issues != nil {
		t.Errorf("within the margin: %+v", issues)
	}
	past, pastQuality := prefixStages(0.25, 0.75, 0.5, 0.5) // median of later 0.5: trails by 0.25
	if issues, _ := applyCacheSteadiness(&pastQuality, past); issues == nil {
		t.Error("beyond the margin: not flagged")
	}
}

// TestASteadyCacheIsNotFlagged: shares within the margin, a cache that loses
// hits at higher rates, too few stages, no shared prefix, no counters.
func TestASteadyCacheIsNotFlagged(t *testing.T) {
	steady, steadyQuality := prefixStages(0.50, 0.55, 0.60)
	falling, fallingQuality := prefixStages(0.60, 0.40, 0.30)
	single, singleQuality := prefixStages(0.10)
	noPrefix, noPrefixQuality := prefixStages(0.10, 0.60, 0.60)
	noPrefix.SteadyCache = false
	noCounters, noCountersQuality := prefixStages(0.10, 0.60, 0.60)
	noCounters.Series = input.NoSignals{}
	for name, testCase := range map[string]struct {
		in      RunInput
		quality spec.RunQuality
	}{
		"within the margin":       {steady, steadyQuality},
		"hits fall with the rate": {falling, fallingQuality},
		"one stage":               {single, singleQuality},
		"no shared prefix":        {noPrefix, noPrefixQuality},
		"no prefix counters":      {noCounters, noCountersQuality},
	} {
		quality := testCase.quality
		if issues, err := applyCacheSteadiness(&quality, testCase.in); err != nil || issues != nil || len(excludedStages(quality)) != 0 {
			t.Errorf("%s: flagged %+v (err %v)", name, issues, err)
		}
	}
}

// offloadStages is prefixStages for a vLLM with LMCache: each stage's prompt
// tokens by source, vLLM's own cache serving gpu[i] and the connector
// offload[i] of 1000 a stage, while vLLM's prefix-cache counters stay at a
// steady 40% throughout (they never see LMCache's tier).
func offloadStages(gpu, offload []float64) (RunInput, spec.RunQuality) {
	in, quality := prefixStages(slices.Repeat([]float64{0.4}, len(gpu))...)
	sources := map[input.Signal][]input.Sample{}
	totals := map[input.Signal]float64{}
	for index := range gpu {
		start := testStart.Add(time.Duration(index) * time.Minute)
		for second := 0; second < 60; second += 5 {
			at := start.Add(time.Duration(second) * time.Second)
			for signal, share := range map[input.Signal]float64{
				input.PromptTokensGPUCache: gpu[index], input.PromptTokensKVOffload: offload[index],
				input.PromptTokensComputed: 1 - gpu[index] - offload[index],
			} {
				sources[signal] = append(sources[signal], input.Sample{At: at, Value: totals[signal]})
				totals[signal] += share * 1000 / 12
			}
		}
	}
	end := testStart.Add(time.Duration(len(gpu)) * time.Minute)
	series := in.Series.(input.MapSignals)
	for signal, samples := range sources {
		series[signal] = append(samples, input.Sample{At: end, Value: totals[signal]})
	}
	return in, quality
}

// TestAFillingLMCacheTierIsNotSteady: with a KV connector serving tokens, the
// check reads what vLLM's cache and the connector served together, so a
// memory tier still filling excludes its stages though vLLM's own counters are
// steady.
func TestAFillingLMCacheTierIsNotSteady(t *testing.T) {
	in, quality := offloadStages([]float64{0.4, 0.4, 0.4, 0.4}, []float64{0.05, 0.35, 0.36, 0.35})
	issues, err := applyCacheSteadiness(&quality, in)
	if err != nil || len(issues) != 1 {
		t.Fatalf("issues %+v, err %v", issues, err)
	}
	if got := excludedStages(quality); !slices.Equal(got, []int{0}) {
		t.Errorf("excluded stages %v, want 0", got)
	}
	if quality.IsExcludedFromComparison {
		t.Error("three steady stages remain, yet the run left comparisons")
	}
	// Left with one steady stage, the run leaves comparisons, so the tuning loop does not rank it.
	short, shortQuality := offloadStages([]float64{0.4, 0.4}, []float64{0.05, 0.35})
	if issues, _ := applyCacheSteadiness(&shortQuality, short); issues == nil || !shortQuality.IsExcludedFromComparison {
		t.Errorf("one steady stage left: issues %+v, excluded from comparison %v", issues, shortQuality.IsExcludedFromComparison)
	}
	steady, steadyQuality := offloadStages([]float64{0.6, 0.4, 0.4}, []float64{0.15, 0.35, 0.35})
	if issues, _ := applyCacheSteadiness(&steadyQuality, steady); issues != nil {
		t.Errorf("a steady total split differently between the caches: %+v", issues)
	}
}

// TestWithoutConnectorTokensThePrefixCountersDecide: a run whose connector
// served nothing is judged on vLLM's prefix-cache counters as before.
func TestWithoutConnectorTokensThePrefixCountersDecide(t *testing.T) {
	in, quality := offloadStages([]float64{0.1, 0.6, 0.6}, []float64{0, 0, 0})
	if issues, _ := applyCacheSteadiness(&quality, in); issues != nil {
		t.Errorf("the counters are steady at 40%%, yet %+v", issues)
	}
}

// TestConversationRunsAreCheckedOnlyWhenStaggered: the workload decides through RunInput.SteadyCache,
// which the analyzer sets for a conversation recorded with the staggered layout; a cold first stage
// is excluded, a primed run passes, and an aligned run (SteadyCache false) is not checked.
func TestConversationRunsAreCheckedOnlyWhenStaggered(t *testing.T) {
	cold, coldQuality := prefixStages(0.05, 0.60, 0.62, 0.61)
	if issues, err := applyCacheSteadiness(&coldQuality, cold); err != nil || len(issues) != 1 || !slices.Equal(excludedStages(coldQuality), []int{0}) {
		t.Errorf("cold first stage: issues %v, err %v, excluded %v", issues, err, excludedStages(coldQuality))
	}
	primed, primedQuality := prefixStages(0.60, 0.62, 0.61)
	if issues, _ := applyCacheSteadiness(&primedQuality, primed); issues != nil || len(excludedStages(primedQuality)) != 0 {
		t.Errorf("primed run flagged: %v", issues)
	}
	aligned, alignedQuality := prefixStages(0.05, 0.60, 0.62, 0.61)
	aligned.SteadyCache = false
	if issues, _ := applyCacheSteadiness(&alignedQuality, aligned); issues != nil || len(excludedStages(alignedQuality)) != 0 {
		t.Errorf("aligned run checked: %v", issues)
	}
}
