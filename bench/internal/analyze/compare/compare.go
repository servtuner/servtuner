// Package compare is the experiment comparison: it
// groups analysed runs into configurations (runs with identical declared
// knobs are repeats), estimates every objective per configuration, ranks
// them, and recommends the winner only when its lead is significant.
//
// It is pure computation over already-loaded runs; reading bundles is the
// caller's job (analyze.LoadComparisonRun). The same runs always give the same
// document: configurations are ordered by their first run id and the pooled
// bootstrap is seeded from the configuration's run ids.
//
// Rules worth knowing:
//
//   - Configurations are keyed by the RunSpec's declared knobs, the
//     experiment's intent. Whether the target really ran them is the quality
//     gate's knob check; a run it excludes from comparison is listed in
//     excluded_runs and takes no part.
//   - Throughput objectives come from each run's SLO-max and use the variance
//     across repeats (a Student t 95% interval on the mean). Latency
//     objectives pool the configuration's per-request records and bootstrap
//     the percentile.
//   - A configuration wins only if its interval does not overlap the
//     runner-up's. When either has a single sample there is no interval, and
//     the lead must exceed twice the 5% noise floor.
//   - A configuration whose every run missed its SLOs at the lowest stage it
//     could judge has no SLO-max, but a ceiling on it. Another configuration
//     wins over it when its interval lies above that ceiling. Any other missing
//     value still means no ranking on that objective.
//   - Different workloads, target types, arrival processes, ladders or SLOs
//     make the runs not comparable: they are still ranked, for inspection,
//     but nothing wins and nothing is recommended. So does a cold start beside
//     a primed run of a workload that reuses KV cache.
//   - A tuning session's experiment holds probe, screening and full-ladder
//     runs (LabelLadder), so its ladders differ by design. When nothing else
//     differs, CompareExperiment ranks the configurations the session
//     confirmed, on their full-ladder runs, as the session itself does; their
//     other runs are excluded, and a configuration with only probe or
//     screening runs is listed with its estimates but not ranked.
//   - A KV offload layer is a varied pseudo-knob (kv_offload), with LMCache's
//     reported settings beside it where they differ, never a reason runs are
//     not comparable. Its changes pair the runs on the ladder most of the
//     pair's runs share, so runs on different ladders still give them, at the
//     highest stage where all those runs held their SLOs.
package compare

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/derive"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// Run is one analysed run, as the comparison needs it.
type Run struct {
	ID       string
	Spec     spec.RunSpec
	Analysis spec.AnalysisResult
	// Model is the run's capacity_model.json; nil when the bundle has none, and
	// the objectives that need it are then unavailable.
	Model *spec.RunCapacityModel
	// KVOffload is the KV offload layer the run's snapshot found
	// (SnapshotKVOffload); nil without a snapshot or a layer.
	KVOffload *spec.KvOffloadInfo
	// Primed says whether the run primed its caches, from phases.json;
	// nil when that was not read, and the RunSpec decides.
	Primed *bool
	// Requests returns every request the stage scheduled, warmup excluded. It
	// is called only for the stages a latency objective or a pairing reads.
	Requests func(stageIndex int) ([]Request, error)
}

// Request is what a comparison reads of one request record.
type Request struct {
	// Index is the record's request_index, nil when the engine did not number it.
	Index *int64
	// TTFT and E2E are the time to first token and end-to-end time of a request
	// that succeeded, nil otherwise (TTFT also without a first token).
	TTFT, E2E *float64
}

// LabelLadder is the RunSpec label a tuning session puts on each run it
// makes: the run's ladder kind, probe, screen or full (the proposal's
// ladder.kind).
const LabelLadder = "servtuner.dev/tuning-ladder"

// Ladder tolerance: offered rates within this fraction are the same stage.
const ladderRelativeTolerance = 1e-6

// DefaultObjective is the comparison's default for a target type: RPS per GPU
// for model servers, RPS per core for routers, and SLO-max RPS otherwise.
func DefaultObjective(targetType spec.TargetType) spec.ObjectiveName {
	switch targetType {
	case spec.TargetTypeVllm, spec.TargetTypeSglang:
		return spec.ObjectiveNameSloRpsPerGpu
	case spec.TargetTypeBifrost, spec.TargetTypeLitellm:
		return spec.ObjectiveNameSloRpsPerCore
	default:
		return spec.ObjectiveNameSloMaxRps
	}
}

// configuration is a group of repeats while the comparison is built.
type configuration struct {
	id    string
	knobs spec.RunSpecKnobs
	runs  []Run
}

// Compare builds comparison.json from the runs, grouped by their declared
// knobs only (the tuning loop's configurations). An objective of "" picks the
// default for the runs' target type.
func Compare(runs []Run, objective spec.ObjectiveName, analyzerVersion string) (spec.Comparison, error) {
	return compareRuns(runs, objective, analyzerVersion, false)
}

// CompareExperiment is Compare for an experiment's runs: KV offload is a
// compared dimension too (kvOffloadKnobs), so a run with LMCache and one
// without are two configurations though they declared the same knobs. A
// tuning session's experiment is ranked on its full-ladder runs
// (sessionRuns).
func CompareExperiment(runs []Run, objective spec.ObjectiveName, analyzerVersion string) (spec.Comparison, error) {
	return compareRuns(runs, objective, analyzerVersion, true)
}

func compareRuns(runs []Run, objective spec.ObjectiveName, analyzerVersion string, experiment bool) (spec.Comparison, error) {
	if len(runs) == 0 {
		return spec.Comparison{}, fmt.Errorf("no runs to compare")
	}
	sorted := append([]Run(nil), runs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for i := 1; i < len(sorted); i++ {
		if sorted[i].ID == sorted[i-1].ID {
			return spec.Comparison{}, fmt.Errorf("run %s is given more than once", sorted[i].ID)
		}
	}
	result := spec.Comparison{
		AnalyzerVersion: analyzerVersion,
		ExcludedRuns:    []spec.ExcludedRun{},
		Configurations:  []spec.KnobConfiguration{},
		Rankings:        []spec.ObjectiveRanking{},
		VariedKnobs:     []string{},
	}
	var included []Run
	for _, run := range sorted {
		if run.Analysis.Quality.IsExcludedFromComparison {
			reason := fmt.Sprintf("quality grade %s: excluded from comparison by the quality gate", run.Analysis.Quality.Grade)
			if codes := issueCodes(run.Analysis.Quality.Issues); codes != "" {
				reason += " (" + codes + ")"
			}
			result.ExcludedRuns = append(result.ExcludedRuns, spec.ExcludedRun{RunId: run.ID, Reason: reason})
			continue
		}
		included = append(included, run)
	}
	var kvOffload map[string]spec.RunSpecKnobs
	if experiment {
		var unknown []Run
		kvOffload, unknown = kvOffloadKnobs(included)
		for _, run := range unknown {
			result.ExcludedRuns = append(result.ExcludedRuns, spec.ExcludedRun{RunId: run.ID,
				Reason: "LMCache's settings were not read for this run, and they differ between the other runs: which configuration it ran is unknown"})
		}
		included = slices.DeleteFunc(included, func(run Run) bool { return slices.ContainsFunc(unknown, func(u Run) bool { return u.ID == run.ID }) })
	}
	if objective == "" {
		objective = DefaultObjective(sorted[0].Spec.Target.Type)
	}
	result.Objective = objective
	result.Experiment = sharedExperiment(sorted)
	var sameApartFromLadder bool
	result.Comparability, sameApartFromLadder = comparability(sorted, included)
	// The runs the ranked configurations are estimated on: every run, or a session's full-ladder runs.
	rankedOn := included
	if experiment && sameApartFromLadder && !result.Comparability.IsComparable {
		if full := fullLadderRuns(included); full != nil {
			rankedOn = full
			result.Comparability, _ = comparability(sorted, full)
		}
	}
	if len(included) == 0 {
		result.Comparability.IsComparable = false
		return result, nil
	}
	configurations, err := group(included, kvOffload)
	if err != nil {
		return spec.Comparison{}, err
	}
	result.VariedKnobs = variedKnobs(configurations)
	ranked, unranked, dropped := splitRanked(configurations, rankedOn)
	for _, run := range dropped {
		result.ExcludedRuns = append(result.ExcludedRuns, spec.ExcludedRun{RunId: run.ID, Reason: droppedReason(run)})
	}
	if len(ranked) < 2 {
		result.Comparability.Issues = append(result.Comparability.Issues, issue(spec.ComparisonIssueCodeTooFewConfigurations, tooFewRanked))
	}
	reference := referenceStage(rankedOn)
	result.ReferenceStageIndex = reference
	rankedEstimates, err := estimateAll(ranked, reference)
	if err != nil {
		return spec.Comparison{}, err
	}
	// An unranked configuration's runs offered other loads, so the reference stage is not theirs: no p95 TTFT there.
	unrankedEstimates, err := estimateAll(unranked, nil)
	if err != nil {
		return spec.Comparison{}, err
	}
	entry := func(config configuration, estimated estimates) spec.KnobConfiguration {
		return spec.KnobConfiguration{
			Id: config.id, Knobs: spec.KnobConfigurationKnobs(config.knobs), RunIds: runIDs(config.runs),
			Objectives: estimated.objectives, ReferenceTtftP95Seconds: estimated.referenceTTFT,
		}
	}
	var rankedConfigurations []spec.KnobConfiguration
	for i, config := range ranked {
		rankedConfigurations = append(rankedConfigurations, entry(config, rankedEstimates[i]))
	}
	judge := judgement{
		comparable:   result.Comparability.IsComparable,
		minRepeats:   minRepeats(ranked),
		fullCoverage: !hasIssue(result.Comparability, spec.ComparisonIssueCodeCoverageIncomplete),
	}
	for _, name := range objectiveOrder(objective) {
		ceilings := map[string]float64{}
		for _, config := range ranked {
			if value, ok := ceiling(config.runs, name); ok {
				ceilings[config.id] = value
			}
		}
		if ranking, ok := rank(rankedConfigurations, name, ceilings, judge); ok {
			result.Rankings = append(result.Rankings, ranking)
		}
	}
	result.ParetoConfigurationIds = pareto(rankedConfigurations, objective)
	// Ranked or not, configurations are listed in the order of their ids, as group made them.
	listed := map[string]spec.KnobConfiguration{}
	for _, config := range rankedConfigurations {
		listed[config.Id] = config
	}
	for i, config := range unranked {
		reason := unrankedReason
		unrankedEntry := entry(config, unrankedEstimates[i])
		unrankedEntry.UnrankedReason = &reason
		listed[config.id] = unrankedEntry
	}
	for _, config := range configurations {
		result.Configurations = append(result.Configurations, listed[config.id])
	}
	for i := range result.Configurations {
		result.Configurations[i].IsPareto = contains(result.ParetoConfigurationIds, result.Configurations[i].Id)
	}
	result.Recommendation = recommend(result, configurations)
	// A KV offload change pairs only runs on one ladder (sharedLadder), so a
	// tuning session's mix of probe, screening and full ladders still has one.
	if sameApartFromLadder {
		// Every configuration with all its runs: the ids are the same, and a change may pair runs not ranked.
		if result.KvOffloadChanges, err = kvOffloadChanges(configurations); err != nil {
			return spec.Comparison{}, err
		}
		if len(result.KvOffloadChanges) > 0 {
			// Runs that measured the same thing share one workload, so the first run's is every run's.
			reuses := reusesKVCache(configurations[0].runs[0])
			result.WorkloadReusesKvCache = &reuses
		}
	}
	return result, nil
}

// ServerKnob is the pseudo-knob that names a run's model server when a
// comparison spans vLLM and SGLang: the server becomes a compared dimension,
// a varied knob like any other.
const ServerKnob = "server"

// crossServerTypes are the target types one comparison may mix: model servers
// that serve the same models on the same GPUs. Routers never mix.
var crossServerTypes = map[spec.TargetType]bool{spec.TargetTypeVllm: true, spec.TargetTypeSglang: true}

// isCrossServer reports whether the runs mix model servers that may be
// compared with each other (comparability decides whether they may here).
func isCrossServer(runs []Run) bool {
	types := map[spec.TargetType]bool{}
	for _, run := range runs {
		if !crossServerTypes[run.Spec.Target.Type] {
			return false
		}
		types[run.Spec.Target.Type] = true
	}
	return len(types) > 1
}

// declaredKnobs are a run's knobs, plus ServerKnob when the comparison mixes
// model servers, and the KV offload pseudo-knobs that vary (kvOffloadKnobs),
// never over a knob the RunSpec declared.
func declaredKnobs(run Run, crossServer bool, kvOffload spec.RunSpecKnobs) spec.RunSpecKnobs {
	if !crossServer && len(kvOffload) == 0 {
		return run.Spec.Knobs
	}
	knobs := spec.RunSpecKnobs{}
	for name, value := range run.Spec.Knobs {
		knobs[name] = value
	}
	if crossServer {
		knobs[ServerKnob] = string(run.Spec.Target.Type)
	}
	for name, value := range kvOffload {
		if _, declared := knobs[name]; !declared {
			knobs[name] = value
		}
	}
	return knobs
}

// group puts runs with identical declared knobs into one configuration,
// ordered by each configuration's first run id. When the runs mix vLLM and
// SGLang, the server is part of the knobs, so the two never share one.
func group(runs []Run, kvOffload map[string]spec.RunSpecKnobs) ([]configuration, error) {
	byKey := map[string]int{}
	var configurations []configuration
	crossServer := isCrossServer(runs)
	for _, run := range runs {
		declared := declaredKnobs(run, crossServer, kvOffload[run.ID])
		key, err := knobKey(declared)
		if err != nil {
			return nil, fmt.Errorf("run %s: %w", run.ID, err)
		}
		index, ok := byKey[key]
		if !ok {
			index = len(configurations)
			byKey[key] = index
			knobs := spec.RunSpecKnobs{}
			for name, value := range declared {
				knobs[name] = value
			}
			configurations = append(configurations, configuration{id: fmt.Sprintf("c%d", index+1), knobs: knobs})
		}
		configurations[index].runs = append(configurations[index].runs, run)
	}
	return configurations, nil
}

// knobKey is a canonical encoding of the knobs: encoding/json sorts map keys,
// and a decoded number is a float64 whether it was written 256 or 256.0.
func knobKey(knobs spec.RunSpecKnobs) (string, error) {
	if knobs == nil {
		knobs = spec.RunSpecKnobs{}
	}
	encoded, err := json.Marshal(knobs)
	if err != nil {
		return "", fmt.Errorf("encode knobs: %w", err)
	}
	return string(encoded), nil
}

func valueKey(value spec.KnobValue) string {
	encoded, _ := json.Marshal(value) // knob values are strings, numbers or booleans
	return string(encoded)
}

// variedKnobs are the knobs whose value (or presence) differs between
// configurations, sorted.
func variedKnobs(configurations []configuration) []string {
	names := map[string]bool{}
	for _, config := range configurations {
		for name := range config.knobs {
			names[name] = true
		}
	}
	varied := []string{}
	for name := range names {
		values := map[string]bool{}
		for _, config := range configurations {
			value, ok := config.knobs[name]
			if !ok {
				values["<absent>"] = true
				continue
			}
			values[valueKey(value)] = true
		}
		if len(values) > 1 {
			varied = append(varied, name)
		}
	}
	sort.Strings(varied)
	return varied
}

// comparability checks that the runs measured the same thing. It looks at
// every run, excluded ones too, because an excluded run that measured
// something else is still a sign the experiment was not run as designed.
// sameApartFromLadder says whether only the ladder, if anything, keeps the
// runs from being comparable: runs that share a ladder may then be paired.
func comparability(all, included []Run) (result spec.Comparability, sameApartFromLadder bool) {
	result = spec.Comparability{IsComparable: true, Issues: []spec.ComparisonIssue{}}
	if len(included) == 0 {
		return result, true
	}
	breaking := func(code spec.ComparisonIssueCode, what string, value func(Run) string, describe ...func(Run) string) {
		if values := distinct(included, value, describe...); len(values) > 1 {
			result.IsComparable = false
			result.Issues = append(result.Issues, issue(code, "%s differ between runs: %s", what, strings.Join(values, "; ")))
		}
	}
	if isCrossServer(included) {
		// vLLM against SGLang: comparable only on the same model and hardware
		// (the workload and SLOs are checked below, as for any comparison).
		breaking(spec.ComparisonIssueCodeTargetTypeDiffers, "models (vLLM and SGLang runs must serve the same model)", func(run Run) string { return run.Spec.Target.Model })
		isUnknown := func(run Run) bool { return gpuSetup(run) == unknownHardware }
		if values := distinct(included, gpuSetup); len(values) > 1 || slices.ContainsFunc(included, isUnknown) {
			result.IsComparable = false
			result.Issues = append(result.Issues, issue(spec.ComparisonIssueCodeHardwareDiffers,
				"vLLM and SGLang runs must run on the same, known hardware (GPU model and count): %s", strings.Join(values, "; ")))
		}
	} else {
		breaking(spec.ComparisonIssueCodeTargetTypeDiffers, "target types", func(run Run) string { return string(run.Spec.Target.Type) })
	}
	breaking(spec.ComparisonIssueCodeWorkloadDiffers, "workloads", workloadHash, workloadLabel)
	breaking(spec.ComparisonIssueCodeArrivalDiffers, "arrival processes", func(run Run) string { return string(run.Spec.Load.Pacing) })
	breaking(spec.ComparisonIssueCodeSlosDiffer, "SLOs", func(run Run) string { return canonical(aggregate.EffectiveSLOs(run.Spec.Slos)) }, slosLabel)
	if slices.ContainsFunc(included, reusesKVCache) {
		// A cold start measures a cache filling; a primed run, a full one. Set
		// side by side, the gap would read as the configuration's.
		breaking(spec.ComparisonIssueCodePrimingDiffers, "how the runs met their caches", priming)
	}
	// Every check above that breaks comparability is one the ladder cannot excuse.
	sameApartFromLadder = result.IsComparable
	if !laddersMatch(included) {
		result.IsComparable = false
		result.Issues = append(result.Issues, issue(spec.ComparisonIssueCodeLadderDiffers,
			"the runs offered different load at some stage: stages cannot be compared by index"))
	}
	if values := distinct(included, hardware); len(values) > 1 && !isCrossServer(included) {
		result.Issues = append(result.Issues, issue(spec.ComparisonIssueCodeHardwareDiffers,
			"hardware profiles differ between runs: %s (comparable only if the hardware is what the experiment varies)", strings.Join(values, "; ")))
	}
	if values := distinct(inExperiments(all), experimentName); len(values) > 1 {
		result.Issues = append(result.Issues, issue(spec.ComparisonIssueCodeExperimentDiffers,
			"the runs belong to different experiments: %s", strings.Join(values, "; ")))
	}
	if missing := missingCatalogs(included); len(missing) > 0 {
		result.Issues = append(result.Issues, issue(spec.ComparisonIssueCodeCoverageIncomplete,
			"catalogs not collected in some runs: %s", strings.Join(missing, ", ")))
	}
	if result.IsComparable {
		if hash := workloadHash(included[0]); hash != "" {
			result.WorkloadHash = &hash
		}
		// A comparison of vLLM against SGLang has no one target type; the
		// server is a varied knob instead.
		if !isCrossServer(included) {
			targetType := included[0].Spec.Target.Type
			result.TargetType = &targetType
		}
		result.WorkloadPreset = sharedPreset(included)
	}
	return result, sameApartFromLadder
}

// unrankedReason is why a session's configuration with no run on its full
// ladder is listed but not ranked.
const unrankedReason = "no run on the session's full ladder, where it ranks the configurations it confirmed"

// droppedReason is why a ranked configuration's run is left out: it is not on
// the session's full ladder.
func droppedReason(run Run) string {
	what := "a run outside the session's full ladder"
	switch spec.ProposalLadderKind(run.Spec.Labels[LabelLadder]) {
	case spec.ProposalLadderKindProbe:
		what = "a probe-ladder run"
	case spec.ProposalLadderKindScreen:
		what = "a screening run"
	case spec.ProposalLadderKindFull:
		what = "a full-ladder run whose load steps differ from the other full-ladder runs'"
	}
	return what + " of a configuration the session ranks on its full-ladder runs"
}

// fullLadderRuns is the tuning session's runs it ranks its confirmed
// configurations on: those labelled full (LabelLadder) that share the full
// ladder most of them ran, so one that stopped early is left out. Ties go to
// the ladder that holds the latest run. nil when the runs are not a
// session's: fewer than two such runs.
func fullLadderRuns(runs []Run) []Run {
	var groups [][]Run
	for _, run := range runs {
		if run.Spec.Labels[LabelLadder] != string(spec.ProposalLadderKindFull) {
			continue
		}
		if i := slices.IndexFunc(groups, func(group []Run) bool { return sameLadder(group[0], run) }); i >= 0 {
			groups[i] = append(groups[i], run)
		} else {
			groups = append(groups, []Run{run})
		}
	}
	var best []Run
	for _, group := range groups {
		// Runs arrive sorted by id (ULIDs), so a group's last run is its latest.
		if len(group) > len(best) || len(group) == len(best) && group[len(group)-1].ID > best[len(best)-1].ID {
			best = group
		}
	}
	if len(best) < 2 {
		return nil
	}
	return best
}

// splitRanked parts the configurations into those ranked, each estimated on
// its runs in rankedOn, and those with no run there, which are listed with
// all their runs but not ranked. dropped is a ranked configuration's runs
// outside rankedOn. Outside a session every run is in rankedOn, so every
// configuration is ranked and nothing is dropped.
func splitRanked(configurations []configuration, rankedOn []Run) (ranked, unranked []configuration, dropped []Run) {
	in := func(run Run) bool { return slices.ContainsFunc(rankedOn, func(r Run) bool { return r.ID == run.ID }) }
	for _, config := range configurations {
		if !slices.ContainsFunc(config.runs, in) {
			unranked = append(unranked, config)
			continue
		}
		for _, run := range config.runs {
			if !in(run) {
				dropped = append(dropped, run)
			}
		}
		config.runs = slices.DeleteFunc(slices.Clone(config.runs), func(run Run) bool { return !in(run) })
		ranked = append(ranked, config)
	}
	return ranked, unranked, dropped
}

// sharedPreset is the workload preset every run named, or nil when any run
// named none or another one.
func sharedPreset(runs []Run) *spec.PresetRef {
	first := runs[0].Spec.WorkloadPreset
	if first == nil {
		return nil
	}
	for _, run := range runs[1:] {
		if preset := run.Spec.WorkloadPreset; preset == nil || *preset != *first {
			return nil
		}
	}
	shared := *first
	return &shared
}

func workloadHash(run Run) string {
	if run.Model == nil {
		return ""
	}
	return run.Model.Identity.WorkloadHash
}

// workloadHashDigits is how much of a workload hash tells two workloads apart in a sentence.
const workloadHashDigits = 8

// workloadLabel names a run's workload for people: its preset, with a short hash
// that tells apart two workloads of one preset (a different pool size).
func workloadLabel(run Run) string {
	hash := workloadHash(run)
	if len(hash) > workloadHashDigits {
		hash = hash[:workloadHashDigits]
	}
	name := "a custom workload"
	if preset := run.Spec.Workload.Preset; preset != nil {
		name = string(*preset)
	}
	if hash == "" {
		return name
	}
	return fmt.Sprintf("%s, workload %s", name, hash)
}

// slosLabel writes a run's SLOs as the run page names them: "TTFT p95 500ms, E2E p95 5s".
func slosLabel(run Run) string {
	slos := aggregate.EffectiveSLOs(run.Spec.Slos)
	if slos == nil {
		return "none"
	}
	var parts []string
	for _, slo := range []struct {
		name  string
		value *spec.Duration
	}{{"TTFT p95", slos.TtftP95}, {"E2E p95", slos.E2EP95}, {"ITL p95", slos.ItlP95}} {
		if slo.value != nil {
			parts = append(parts, fmt.Sprintf("%s %s", slo.name, *slo.value))
		}
	}
	if slos.MaxErrorRate != nil {
		parts = append(parts, fmt.Sprintf("error rate %s%%", derive.FormatNumber(100**slos.MaxErrorRate)))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// unknownHardware is a run without a hardware profile.
const unknownHardware = "unknown"

// gpuSetup is what a vLLM-against-SGLang comparison needs to match: the GPU model and
// how many one replica uses, from a profile captured on Kubernetes or declared for
// a target outside it. Driver, CUDA, CPU and instance type may differ. Model names
// are compared without case or punctuation, so a node label (NVIDIA-A100-SXM4-80GB)
// matches the name nvidia-smi reports (NVIDIA A100-SXM4-80GB).
func gpuSetup(run Run) string {
	profile := run.Analysis.HardwareProfile
	if profile == nil || profile.Accelerator == acceleratorUnknown {
		return unknownHardware
	}
	count := 0
	if profile.GpuCountPerPod != nil {
		count = *profile.GpuCountPerPod
	}
	return fmt.Sprintf("%d x %s", count, normalizedAccelerator(profile.Accelerator))
}

// acceleratorUnknown is a profile's accelerator for GPUs no node label names.
const acceleratorUnknown = "unknown"

func normalizedAccelerator(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return strings.Join(words, "-")
}

func hardware(run Run) string {
	if run.Analysis.HardwareProfileId == nil {
		return unknownHardware
	}
	return *run.Analysis.HardwareProfileId
}

func experimentName(run Run) string { return *run.Spec.Experiment }

// inExperiments are the runs whose RunSpec names an experiment. One that names
// none was put in this one later (a follow-up's source run) or was picked by
// hand: it belongs to no other.
func inExperiments(runs []Run) []Run {
	var named []Run
	for _, run := range runs {
		if run.Spec.Experiment != nil {
			named = append(named, run)
		}
	}
	return named
}

func sharedExperiment(runs []Run) *string {
	named := inExperiments(runs)
	if values := distinct(named, experimentName); len(values) != 1 {
		return nil
	}
	return new(*named[0].Spec.Experiment)
}

func canonical(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("unencodable: %v", err)
	}
	return string(encoded)
}

// distinct returns the different values of value over runs, each with the
// first run id that has it, in run order. A describe function words a value
// for people (a preset name, not a hash); the values still decide what differs.
func distinct(runs []Run, value func(Run) string, describe ...func(Run) string) []string {
	seen := map[string]bool{}
	var values []string
	for _, run := range runs {
		v := value(run)
		if seen[v] {
			continue
		}
		seen[v] = true
		label := v
		if len(describe) > 0 {
			label = describe[0](run)
		}
		if label == "" {
			label = "(none)"
		}
		values = append(values, fmt.Sprintf("%s (%s)", label, run.ID))
	}
	return values
}

// laddersMatch reports whether every run has the same ladder as the first.
func laddersMatch(runs []Run) bool {
	return !slices.ContainsFunc(runs[1:], func(run Run) bool { return !sameLadder(runs[0], run) })
}

// sameLadder reports whether two runs have the same stages offering the same
// RPS at each index.
func sameLadder(x, y Run) bool {
	first, stages := x.Analysis.Stages, y.Analysis.Stages
	if len(stages) != len(first) {
		return false
	}
	for i := range stages {
		a, b := stages[i].OfferedRps, first[i].OfferedRps
		if stages[i].StageIndex != first[i].StageIndex || math.Abs(a-b) > ladderRelativeTolerance*math.Max(math.Abs(a), math.Abs(b)) {
			return false
		}
	}
	return true
}

func missingCatalogs(runs []Run) []string {
	missing := map[string]bool{}
	for _, run := range runs {
		if run.Analysis.Quality.Coverage == nil {
			continue
		}
		for _, catalog := range run.Analysis.Quality.Coverage.Catalogs {
			if !catalog.IsCollected {
				missing[string(catalog.Catalog)] = true
			}
		}
	}
	names := make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// referenceStage is the highest stage index that is valid and not excluded in
// every run, or nil when there is none.
func referenceStage(runs []Run) *int {
	return highestStage(runs, nil)
}

// sustainedStage is the highest stage index that is valid and not excluded in
// every run, and where every run met its SLOs, or nil when there is none.
func sustainedStage(runs []Run) *int {
	return highestStage(runs, aggregate.MeetsSLOs)
}

// highestStage is the highest stage index that is valid and not excluded in
// every run, and where every run's stage holds when holds is not nil, or nil
// when there is none.
func highestStage(runs []Run, holds func(spec.StageAggregate) bool) *int {
	counts := map[int]int{}
	for _, run := range runs {
		for _, stage := range run.Analysis.Quality.Stages {
			if !stage.IsValid || stage.IsExcluded {
				continue
			}
			if holds != nil {
				if measured, ok := stageAggregate(run, stage.StageIndex); !ok || !holds(measured) {
					continue
				}
			}
			counts[stage.StageIndex]++
		}
	}
	best := -1
	for index, count := range counts {
		if count == len(runs) && index > best {
			best = index
		}
	}
	if best < 0 {
		return nil
	}
	return &best
}

func issue(code spec.ComparisonIssueCode, format string, args ...any) spec.ComparisonIssue {
	return spec.ComparisonIssue{Code: code, Message: fmt.Sprintf(format, args...)}
}

func hasIssue(comparability spec.Comparability, code spec.ComparisonIssueCode) bool {
	for _, found := range comparability.Issues {
		if found.Code == code {
			return true
		}
	}
	return false
}

func runIDs(runs []Run) []string {
	ids := make([]string, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}
	return ids
}

func minRepeats(configurations []configuration) int {
	least := math.MaxInt
	for _, config := range configurations {
		least = min(least, len(config.runs))
	}
	return least
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// issueCodes lists a run's quality issue codes, once each, in order: why the gate left it out.
func issueCodes(issues []spec.QualityIssue) string {
	var codes []string
	for _, issue := range issues {
		if code := string(issue.Code); !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	return strings.Join(codes, ", ")
}
