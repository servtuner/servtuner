package compare

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/quality"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// objectiveOrder is every objective, the primary one first, so rankings list
// the one the recommendation uses first.
func objectiveOrder(primary spec.ObjectiveName) []spec.ObjectiveName {
	order := []spec.ObjectiveName{primary}
	for _, name := range []spec.ObjectiveName{
		spec.ObjectiveNameSloMaxRps, spec.ObjectiveNameSloRpsPerReplica, spec.ObjectiveNameSloRpsPerCore,
		spec.ObjectiveNameSloRpsPerGpu, spec.ObjectiveNameTokensPerSPerGpu, spec.ObjectiveNameP95TtftAtTargetRps,
		spec.ObjectiveNameInfraCostPer1KRequests, spec.ObjectiveNameInfraCostPer1MOutputTokens,
		spec.ObjectiveNameCostPer1KRequests, spec.ObjectiveNameCostPer1MOutputTokens,
	} {
		if name != primary {
			order = append(order, name)
		}
	}
	return order
}

// direction is whether more of the objective is better.
func direction(name spec.ObjectiveName) spec.ObjectiveDirection {
	switch name {
	case spec.ObjectiveNameP95TtftAtTargetRps, spec.ObjectiveNameInfraCostPer1KRequests, spec.ObjectiveNameInfraCostPer1MOutputTokens,
		spec.ObjectiveNameCostPer1KRequests, spec.ObjectiveNameCostPer1MOutputTokens:
		return spec.ObjectiveDirectionMinimize
	}
	return spec.ObjectiveDirectionMaximize
}

// estimates are one configuration's objective estimates and its p95 TTFT at
// the reference stage.
type estimates struct {
	objectives    []spec.ObjectiveEstimate
	referenceTTFT *spec.ObjectiveInterval
}

func estimateAll(configurations []configuration, reference *int) ([]estimates, error) {
	result := make([]estimates, len(configurations))
	for i, config := range configurations {
		for _, name := range objectiveOrder(spec.ObjectiveNameSloMaxRps) {
			var interval spec.ObjectiveInterval
			var err error
			if name == spec.ObjectiveNameP95TtftAtTargetRps {
				interval, err = ttftAtTargetRPS(config)
			} else {
				interval = acrossRepeats(config.runs, perRun[name], direction(name), !perRequest[name])
			}
			if err != nil {
				return nil, fmt.Errorf("configuration %s, %s: %w", config.id, name, err)
			}
			result[i].objectives = append(result[i].objectives, spec.ObjectiveEstimate{Objective: name, Estimate: interval})
		}
		if reference != nil {
			interval, err := pooledTTFTP95(config, *reference)
			if err != nil {
				return nil, fmt.Errorf("configuration %s, p95 TTFT at stage %d: %w", config.id, *reference, err)
			}
			result[i].referenceTTFT = &interval
		}
	}
	return result, nil
}

// perRunValue is an objective's value for one run, or why it has none.
type perRunValue func(Run) (float64, string)

var perRun = map[spec.ObjectiveName]perRunValue{
	spec.ObjectiveNameSloMaxRps:                  sloMax,
	spec.ObjectiveNameSloRpsPerReplica:           perReplica,
	spec.ObjectiveNameSloRpsPerCore:              perCore,
	spec.ObjectiveNameSloRpsPerGpu:               perGPU,
	spec.ObjectiveNameTokensPerSPerGpu:           tokensPerGPU,
	spec.ObjectiveNameInfraCostPer1KRequests:     infraCostPer1KRequests,
	spec.ObjectiveNameInfraCostPer1MOutputTokens: infraCostPer1MOutputTokens,
	spec.ObjectiveNameCostPer1KRequests:          tokenCostPer1KRequests,
	spec.ObjectiveNameCostPer1MOutputTokens:      tokenCostPer1MOutputTokens,
}

// perRequest are the objectives priced per request rather than read off the
// SLO-max rate.
var perRequest = map[spec.ObjectiveName]bool{
	spec.ObjectiveNameCostPer1KRequests:     true,
	spec.ObjectiveNameCostPer1MOutputTokens: true,
}

// tokenCost is the capacity model's priced requests.
func tokenCost(run Run) (*spec.TokenCost, string) {
	if run.Model == nil || run.Model.TokenCost == nil {
		return nil, "the run has no token prices (analysis.token_pricing)"
	}
	cost := run.Model.TokenCost
	if !cost.IsPriced {
		reason := "the requests are unpriced"
		if cost.Reason != nil {
			reason += ": " + *cost.Reason
		}
		return nil, reason
	}
	return cost, ""
}

func tokenCostPer1KRequests(run Run) (float64, string) {
	cost, reason := tokenCost(run)
	if reason != "" {
		return 0, reason
	}
	if cost.UsdPer1KRequests == nil {
		return 0, "no cost per request was computed"
	}
	return *cost.UsdPer1KRequests, ""
}

func tokenCostPer1MOutputTokens(run Run) (float64, string) {
	cost, reason := tokenCost(run)
	if reason != "" {
		return 0, reason
	}
	if cost.UsdPer1MOutputTokens == nil {
		return 0, "the requests produced no output tokens"
	}
	return *cost.UsdPer1MOutputTokens, ""
}

// secondsPerHour turns a per-replica hourly price into a per-request cost.
const secondsPerHour = 3600

// replicaHourlyCost is the capacity model's priced replica.
func replicaHourlyCost(run Run) (float64, string) {
	if run.Model == nil || run.Model.InfraCost == nil {
		return 0, "the run has no infrastructure prices (analysis.infra_pricing)"
	}
	cost := run.Model.InfraCost
	if !cost.IsPriced || cost.UsdPerReplicaHour == nil {
		reason := "the replica is unpriced"
		if cost.Reason != nil {
			reason += ": " + *cost.Reason
		}
		return 0, reason
	}
	return *cost.UsdPerReplicaHour, ""
}

// infraCostPer1KRequests is a replica's hourly cost over the requests it
// serves in an hour at its SLO-max, per thousand: a replica runs at SLO-max
// RPS, so this is the cost of the capacity a request uses.
func infraCostPer1KRequests(run Run) (float64, string) {
	perHour, reason := replicaHourlyCost(run)
	if reason != "" {
		return 0, reason
	}
	rps, reason := perReplica(run)
	if reason != "" {
		return 0, reason
	}
	return perHour / (rps * secondsPerHour) * 1000, ""
}

// InfraUnitCosts is a priced replica's cost per thousand requests and per
// million output tokens at the run's SLO-max: the same numbers the
// infrastructure cost objectives rank by, so servtuner analyze writes them into the
// run's own capacity.json. reason says why either is missing.
func InfraUnitCosts(analysis spec.AnalysisResult, cost *spec.InfraCost) (per1k, per1m *float64, reason string) {
	run := Run{Analysis: analysis, Model: &spec.RunCapacityModel{InfraCost: cost}}
	if value, why := infraCostPer1KRequests(run); why == "" {
		per1k = &value
	} else {
		reason = why
	}
	if value, why := infraCostPer1MOutputTokens(run); why == "" {
		per1m = &value
	} else if reason == "" {
		reason = why
	}
	return per1k, per1m, reason
}

// infraCostPer1MOutputTokens is the same per million output tokens, from the
// SLO-max stage's output token rate per replica.
func infraCostPer1MOutputTokens(run Run) (float64, string) {
	perHour, reason := replicaHourlyCost(run)
	if reason != "" {
		return 0, reason
	}
	if _, reason := sloMax(run); reason != "" {
		return 0, reason
	}
	index := run.Analysis.Capacity.SloMax.ValidStageIndex
	stage, ok := stageAggregate(run, index)
	if !ok || stage.OutputTokensPerSecond == nil || *stage.OutputTokensPerSecond <= 0 {
		return 0, fmt.Sprintf("stage %d has no output token rate", index)
	}
	count, reason := replicas(run)
	if reason != "" {
		return 0, reason
	}
	return perHour / (*stage.OutputTokensPerSecond / float64(count) * secondsPerHour) * 1e6, ""
}

func sloMax(run Run) (float64, string) {
	if run.Analysis.Capacity.SloMax == nil {
		return 0, "no stage is valid and meets the SLOs, so there is no SLO-max"
	}
	// An analysis from before servtuner counted failures without a stated max_error_rate may hold
	// an SLO-max its own stage no longer supports.
	index := run.Analysis.Capacity.SloMax.ValidStageIndex
	if stage, ok := stageAggregate(run, index); ok && stage.Requests > 0 {
		rate := float64(stage.Errors) / float64(stage.Requests)
		if slos := aggregate.EffectiveSLOs(run.Spec.Slos); slos != nil && slos.MaxErrorRate != nil && rate > *slos.MaxErrorRate {
			return 0, fmt.Sprintf("%.0f%% of stage %d's requests failed, which its analysis, by an older servtuner, does not count: analyze the run again", 100*rate, index)
		}
	}
	return run.Analysis.Capacity.SloMax.Rps, ""
}

// ceiling is what every run's value of the objective is below when no run
// held its SLOs even at the lowest stage it could judge: the highest of those
// stages' loads, over the replicas or GPUs the objective divides by. ok is
// false when some run gives no such ceiling, or the objective is not a rate
// read off the SLO-max.
func ceiling(runs []Run, name spec.ObjectiveName) (highest float64, ok bool) {
	for _, run := range runs {
		load, failed := lowestLoadMissed(run)
		if !failed {
			return 0, false
		}
		share := 1
		switch name {
		case spec.ObjectiveNameSloMaxRps:
		case spec.ObjectiveNameSloRpsPerReplica:
			share = readyReplicas(run)
		case spec.ObjectiveNameSloRpsPerGpu:
			share = readyReplicas(run) * gpusPerReplica(run)
		default:
			return 0, false
		}
		if share <= 0 {
			return 0, false
		}
		highest = max(highest, load/float64(share))
	}
	return highest, len(runs) > 0
}

// lowestLoadMissed is the load of the lowest stage a run without an SLO-max
// was judged at, which it failed: a usable stage with a measured miss, or one
// where the target fell behind. Stages with too few samples to judge are
// passed over, as the SLO-max scan does. A run that met its SLOs at any stage
// has no such load, whatever else is wrong with that stage: a cold first stage
// is no limit. The load is the higher of the offered and achieved rate, so the
// ceiling is never too low.
func lowestLoadMissed(run Run) (float64, bool) {
	if run.Analysis.Capacity.SloMax != nil {
		return 0, false
	}
	if slices.ContainsFunc(run.Analysis.Stages, metEverySLO) {
		return 0, false
	}
	for _, verdict := range run.Analysis.Quality.Stages {
		stage, found := stageAggregate(run, verdict.StageIndex)
		if !found {
			continue
		}
		isMeasuredMiss := verdict.IsValid && !verdict.IsExcluded && slices.ContainsFunc(stage.SloResults,
			func(result spec.SloResult) bool { return !result.IsMet && result.Observed != nil })
		if isMeasuredMiss || len(stage.SloResults) > 0 && quality.IsExcludedAsSaturated(verdict) {
			return max(stage.OfferedRps, stage.AchievedRps), true
		}
	}
	return 0, false
}

// metEverySLO reports whether the stage was judged and missed nothing.
func metEverySLO(stage spec.StageAggregate) bool {
	return len(stage.SloResults) > 0 && !slices.ContainsFunc(stage.SloResults, func(result spec.SloResult) bool { return !result.IsMet })
}

// readyReplicas and gpusPerReplica are read apart from the SLO-max's own
// per-replica figures, which a run without an SLO-max does not have. 0 is
// unknown.
func readyReplicas(run Run) int {
	if run.Model == nil {
		return 0
	}
	return run.Model.ReadyReplicas
}

func gpusPerReplica(run Run) int {
	if profile := run.Analysis.HardwareProfile; profile != nil && profile.GpuCountPerPod != nil {
		return *profile.GpuCountPerPod
	}
	return 0
}

func replicas(run Run) (int, string) {
	if run.Analysis.Capacity.PerReplica == nil || run.Analysis.Capacity.PerReplica.ReadyReplicas <= 0 {
		return 0, "the ready replica count is unknown"
	}
	return run.Analysis.Capacity.PerReplica.ReadyReplicas, ""
}

func perReplica(run Run) (float64, string) {
	rps, reason := sloMax(run)
	if reason != "" {
		return 0, reason
	}
	count, reason := replicas(run)
	if reason != "" {
		return 0, reason
	}
	return rps / float64(count), ""
}

// perCore divides by the cores the configuration needs: the sized CPU request
// per replica times the replicas, so a configuration that
// needs fewer cores for the same SLO-max scores higher.
func perCore(run Run) (float64, string) {
	rps, reason := perReplica(run)
	if reason != "" {
		return 0, reason
	}
	if run.Model == nil || run.Model.PerReplica == nil || run.Model.PerReplica.CpuRequestCores <= 0 {
		return 0, "the capacity model has no sized CPU request"
	}
	return rps / run.Model.PerReplica.CpuRequestCores, ""
}

func gpus(run Run) (int, string) {
	perReplica := run.Analysis.Capacity.PerReplica
	if perReplica == nil || perReplica.TotalGpus == nil || *perReplica.TotalGpus <= 0 {
		return 0, "the run has no GPU count"
	}
	return *perReplica.TotalGpus, ""
}

func perGPU(run Run) (float64, string) {
	rps, reason := sloMax(run)
	if reason != "" {
		return 0, reason
	}
	count, reason := gpus(run)
	if reason != "" {
		return 0, reason
	}
	return rps / float64(count), ""
}

// tokensPerGPU is the output token rate at the SLO-max's valid stage.
func tokensPerGPU(run Run) (float64, string) {
	if _, reason := sloMax(run); reason != "" {
		return 0, reason
	}
	index := run.Analysis.Capacity.SloMax.ValidStageIndex
	stage, ok := stageAggregate(run, index)
	if !ok || stage.OutputTokensPerSecond == nil {
		return 0, fmt.Sprintf("stage %d has no output token rate", index)
	}
	count, reason := gpus(run)
	if reason != "" {
		return 0, reason
	}
	return *stage.OutputTokensPerSecond / float64(count), ""
}

func stageAggregate(run Run, index int) (spec.StageAggregate, bool) {
	for _, stage := range run.Analysis.Stages {
		if stage.StageIndex == index {
			return stage, true
		}
	}
	return spec.StageAggregate{}, false
}

// acrossRepeats is the mean of the runs' values with a Student t 95%
// interval, a single sample with no interval, or unavailable when any run has
// no value: a mean over the runs that happen to have one would hide a failure.
//
// A run that never failed its SLOs is censored: its true value is better
// than measured, a lower bound when more is better and an upper bound when
// less is (a cost per request divides by the SLO-max).
//
// A censored run at or below the measured runs' mean says nothing the
// measured runs do not: pooled, it would only pull the mean down and widen
// the interval, so it is left out and counted (floors_left_out). One above
// that mean is a rate the configuration held and its measured runs fall
// short of, so it stays, and the estimate stays a bound.
//
// readsSLOMax is false for an objective measured per request at the SLO-max
// stage (token cost): censoring does not bound it.
func acrossRepeats(runs []Run, value perRunValue, dir spec.ObjectiveDirection, readsSLOMax bool) spec.ObjectiveInterval {
	floors := 0
	if readsSLOMax {
		runs, floors = measuredRuns(runs)
	}
	values := make([]float64, 0, len(runs))
	firstReason := ""
	for _, run := range runs {
		v, reason := value(run)
		if reason != "" {
			firstReason = cmp.Or(firstReason, reason)
			continue
		}
		values = append(values, v)
	}
	if missing := len(runs) - len(values); missing > 0 {
		if len(runs) > 1 {
			firstReason = fmt.Sprintf("%d of %d runs: %s", missing, len(runs), firstReason)
		}
		return unavailable(len(runs), firstReason)
	}
	mean := aggregate.Mean(values)
	bound := readsSLOMax && anyCensored(runs)
	interval := spec.ObjectiveInterval{Value: &mean, Samples: len(values), FloorsLeftOut: floors}
	interval.IsLowerBound = bound && dir == spec.ObjectiveDirectionMaximize
	interval.IsUpperBound = bound && dir == spec.ObjectiveDirectionMinimize
	if len(values) == 1 {
		method := spec.IntervalMethodSingleSample
		interval.Method = &method
		return interval
	}
	half := aggregate.THalfWidth(values)
	low, high := math.Max(mean-half, 0), mean+half
	method := spec.IntervalMethodRepeats
	interval.CiLow, interval.CiHigh, interval.Method = &low, &high, &method
	return interval
}

// anyCensored reports whether some run never failed its SLOs within its
// ladder: its SLO-max is then the top stage's rate, a lower bound. Every
// per-run objective is read at the SLO-max, so all of them inherit it.
func anyCensored(runs []Run) bool {
	return slices.ContainsFunc(runs, isFloor)
}

// isFloor reports whether the run's SLO-max is a floor (see anyCensored).
func isFloor(run Run) bool {
	sloMax := run.Analysis.Capacity.SloMax
	return sloMax != nil && sloMax.FailedStageIndex == nil && !sloMax.IsInterpolated
}

// measuredRuns leaves out the floors at or below the mean SLO-max of the runs
// that are not floors, and says how many; with no such run, it keeps them all.
func measuredRuns(runs []Run) ([]Run, int) {
	var rates []float64
	for _, run := range runs {
		if sloMax := run.Analysis.Capacity.SloMax; sloMax != nil && !isFloor(run) {
			rates = append(rates, sloMax.Rps)
		}
	}
	if len(rates) == 0 {
		return runs, 0
	}
	mean := aggregate.Mean(rates)
	kept := slices.DeleteFunc(slices.Clone(runs), func(run Run) bool {
		return isFloor(run) && run.Analysis.Capacity.SloMax.Rps <= mean
	})
	return kept, len(runs) - len(kept)
}

func unavailable(samples int, reason string) spec.ObjectiveInterval {
	return spec.ObjectiveInterval{Samples: samples, UnavailableReason: &reason}
}

// ttftAtTargetRPS is the pooled p95 TTFT at the stage offering
// analysis.target_rps, which must be valid in every run of the configuration.
func ttftAtTargetRPS(config configuration) (spec.ObjectiveInterval, error) {
	target := config.runs[0].Spec.Analysis
	if target == nil || target.TargetRps == nil {
		return unavailable(0, "the RunSpec sets no analysis.target_rps"), nil
	}
	index, reason := stageOffering(config.runs, *target.TargetRps)
	if reason != "" {
		return unavailable(0, reason), nil
	}
	return pooledTTFTP95(config, index)
}

// stageOffering finds the stage index offering rps in every run, valid in all.
func stageOffering(runs []Run, rps float64) (int, string) {
	index := -1
	for _, stage := range runs[0].Analysis.Stages {
		if math.Abs(stage.OfferedRps-rps) <= ladderRelativeTolerance*rps {
			index = stage.StageIndex
		}
	}
	if index < 0 {
		return 0, fmt.Sprintf("no stage offers the target %g RPS", rps)
	}
	for _, run := range runs {
		if !stageIsUsable(run, index) {
			return 0, fmt.Sprintf("stage %d (the target %g RPS) is not valid in run %s", index, rps, run.ID)
		}
	}
	return index, ""
}

func stageIsUsable(run Run, index int) bool {
	for _, stage := range run.Analysis.Quality.Stages {
		if stage.StageIndex == index {
			return stage.IsValid && !stage.IsExcluded
		}
	}
	return false
}

// pooledTTFTP95 bootstraps the p95 of the TTFTs of every run of the
// configuration at the stage, with the per-run analysis's own Rule A sample
// requirement and a seed from the run ids, so it is reproducible.
func pooledTTFTP95(config configuration, stageIndex int) (spec.ObjectiveInterval, error) {
	var pooled []float64
	for _, run := range config.runs {
		if run.Requests == nil {
			return unavailable(0, fmt.Sprintf("run %s has no request records", run.ID)), nil
		}
		requests, err := run.Requests(stageIndex)
		if err != nil {
			return spec.ObjectiveInterval{}, fmt.Errorf("run %s: %w", run.ID, err)
		}
		for _, request := range requests {
			if request.TTFT != nil {
				pooled = append(pooled, *request.TTFT)
			}
		}
	}
	label := fmt.Sprintf("stage-%d/ttft", stageIndex)
	summary := aggregate.Summarize(strings.Join(runIDs(config.runs), ","), label, pooled)
	if summary == nil {
		return unavailable(0, fmt.Sprintf("no request at stage %d has a TTFT", stageIndex)), nil
	}
	p95 := summary.P95Seconds
	if p95.Value == nil {
		return unavailable(p95.Samples, *p95.InsufficientSamplesReason), nil
	}
	method := spec.IntervalMethodBootstrap
	return spec.ObjectiveInterval{Value: p95.Value, CiLow: p95.CiLow, CiHigh: p95.CiHigh, Method: &method, Samples: p95.Samples}, nil
}
