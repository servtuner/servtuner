package compare

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// KV offload as a compared dimension. A run with LMCache and one without, on
// the same workload, model, GPU and SLOs, answer "what does KV offload do
// here?", so KV offload is a varied pseudo-knob like the server, never a
// reason the runs are not comparable. LMCache's own settings, as its frontend
// reported them, are varied knobs too, so two LMCache configurations are two
// configurations even when the RunSpecs declared no knobs.
const (
	// KVOffloadKnob names a run's KV offload layer ("lmcache"), or kvOffloadNone.
	KVOffloadKnob = target.KnobKVOffload
	// kvOffloadNone is KVOffloadKnob's value for a run without one.
	kvOffloadNone = target.KVOffloadOff
	// The settings LMCache's frontend reports, under the names of the knobs that
	// set them, so a RunSpec that declares the knob keeps its own value.
	kvOffloadMemoryTierKnob = "lmcache.l1_size_gb"
	kvOffloadChunkKnob      = "lmcache.chunk_size"
	// kvOffloadStorageKnob lists the storage tiers' types in cascade order; no
	// one knob sets them.
	kvOffloadStorageKnob = "kv_offload.storage_tiers"
	// gibibyte is LMCache's GB (--l1-size-gb allocates size x 1024^3 bytes).
	gibibyte = 1 << 30
	// memoryTierDecimals rounds the tier's size in GB, so the bytes LMCache
	// allocated read back as the size that was asked for.
	memoryTierDecimals = 2
)

// kvOffloadKnobs are the KV offload pseudo-knobs of each run, keyed by run
// id: only those that vary between the runs, so a comparison where every run
// has the same layer, or none, is unchanged. kv_offload varies when some runs
// have a layer and some another or none. An LMCache setting varies when the
// LMCache runs that reported it reported different values. An LMCache run
// that did not report a setting that varies, and did not declare it as a knob,
// ran an unknown configuration: it is returned in unknown, for the caller to
// exclude, rather than merged with runs it may not repeat.
func kvOffloadKnobs(runs []Run) (knobs map[string]spec.RunSpecKnobs, unknown []Run) {
	candidates := make([]spec.RunSpecKnobs, len(runs))
	for i, run := range runs {
		candidates[i] = candidateKVOffloadKnobs(run)
	}
	isLMCache := func(i int) bool { return candidates[i][KVOffloadKnob] == string(spec.KvOffloadKindLmcache) }
	varies := func(name string, among func(int) bool) bool {
		values := map[string]bool{}
		for i := range candidates {
			if value, ok := candidates[i][name]; ok && among(i) {
				values[valueKey(value)] = true
			}
		}
		return len(values) > 1
	}
	var names []string
	if varies(KVOffloadKnob, func(int) bool { return true }) {
		names = append(names, KVOffloadKnob)
	}
	isUnknown := map[int]bool{}
	for _, name := range []string{kvOffloadMemoryTierKnob, kvOffloadChunkKnob, kvOffloadStorageKnob} {
		if !varies(name, isLMCache) {
			continue
		}
		names = append(names, name)
		for i, run := range runs {
			// A run that declared the knob in its RunSpec is known by it, read or not.
			_, declared := run.Spec.Knobs[name]
			if _, ok := candidates[i][name]; isLMCache(i) && !ok && !declared {
				isUnknown[i] = true
			}
		}
	}
	knobs = map[string]spec.RunSpecKnobs{}
	for i, run := range runs {
		if isUnknown[i] {
			unknown = append(unknown, run)
			continue
		}
		own := spec.RunSpecKnobs{}
		for _, name := range names {
			if value, ok := candidates[i][name]; ok {
				own[name] = value
			}
		}
		if len(own) > 0 {
			knobs[run.ID] = own
		}
	}
	return knobs, unknown
}

// kvOffloadKind is the run's KV offload layer: what its snapshot found, else
// what its RunSpec named.
func kvOffloadKind(run Run) string {
	if run.KVOffload != nil {
		return string(run.KVOffload.Type)
	}
	if run.Spec.Target.KvOffload != nil {
		return string(run.Spec.Target.KvOffload.Type)
	}
	return kvOffloadNone
}

// candidateKVOffloadKnobs are every KV offload pseudo-knob the run has a value
// for: its layer, and the settings its LMCache frontend reported.
func candidateKVOffloadKnobs(run Run) spec.RunSpecKnobs {
	knobs := spec.RunSpecKnobs{KVOffloadKnob: kvOffloadKind(run)}
	if run.KVOffload == nil || run.KVOffload.Server == nil {
		return knobs
	}
	server := run.KVOffload.Server
	if tier := server.MemoryTier; tier != nil && tier.CapacityBytes > 0 {
		scale := math.Pow(10, memoryTierDecimals)
		knobs[kvOffloadMemoryTierKnob] = math.Round(float64(tier.CapacityBytes)/gibibyte*scale) / scale
	}
	if server.ChunkSizeTokens != nil {
		knobs[kvOffloadChunkKnob] = float64(*server.ChunkSizeTokens) // knob numbers are float64, as decoded JSON
	}
	// A frontend that was read and lists no storage tier has none.
	knobs[kvOffloadStorageKnob] = kvOffloadNone
	if len(server.StorageTiers) > 0 {
		knobs[kvOffloadStorageKnob] = strings.Join(server.StorageTiers, ",")
	}
	return knobs
}

// SnapshotKVOffload is the KV offload a snapshot found on the target's
// workloads, preferring one whose LMCache frontend was read; nil without one.
func SnapshotKVOffload(snapshot *spec.TargetSnapshot) *spec.KvOffloadInfo {
	if snapshot == nil {
		return nil
	}
	var found *spec.KvOffloadInfo
	for _, workload := range snapshot.Workloads {
		if workload.TargetInfo == nil || workload.TargetInfo.KvOffload == nil {
			continue
		}
		offload := workload.TargetInfo.KvOffload
		if offload.Server != nil {
			return offload
		}
		if found == nil {
			found = offload
		}
	}
	return found
}

// reusesKVCache reports whether the run's workload reuses KV cache, shared
// prefixes or conversations: only then is there anything to prime.
func reusesKVCache(run Run) bool {
	dataset := run.Spec.Workload.Dataset
	return run.Spec.Workload.Conversation != nil || (dataset != nil && dataset.SharedPrefix != nil)
}

// priming is how a run met its caches: as phases.json recorded it, else as
// bench decides it from the RunSpec (engine.PrimeCount):
// primed (each shared prefix, or one conversation cycle, sent before the first stage), or a cold
// start (load.prime off, an engine that does not prime, or a sharded run).
func priming(run Run) string {
	// What the run did, when phases.json said: a run from before priming, or
	// whose priming requests all failed, primed nothing whatever its RunSpec.
	if run.Primed != nil {
		if *run.Primed {
			return "primed"
		}
		return "cold start"
	}
	if engine.PrimeCount(run.Spec) > 0 {
		return "primed"
	}
	return "cold start"
}

// lmcacheKnobPrefix starts every LMCache knob, read from its frontend or
// declared in a RunSpec.
const lmcacheKnobPrefix = "lmcache."

// isKVOffloadKnob reports whether a knob belongs to the KV offload layer, so a
// configuration and its baseline may differ in it.
func isKVOffloadKnob(name string) bool {
	return name == KVOffloadKnob || name == kvOffloadStorageKnob || strings.HasPrefix(name, lmcacheKnobPrefix)
}

// stagePart reads one part of a stage's mean response time, false when the
// stage has none.
type stagePart func(spec.StageAggregate) (float64, bool)

// splitMissing names what a split part needs when a run lacks it.
const splitMissing = "response time split"

// splitPart is a part of the stage's response time split.
func splitPart(of func(spec.ResponseTimeSplit) float64) stagePart {
	return func(stage spec.StageAggregate) (float64, bool) {
		if stage.ResponseTimeSplit == nil {
			return 0, false
		}
		return of(*stage.ResponseTimeSplit), true
	}
}

// e2eMean is the stage's mean end-to-end time, the client's own.
func e2eMean(stage spec.StageAggregate) (float64, bool) {
	if stage.E2E == nil || stage.E2E.MeanSeconds == nil {
		return 0, false
	}
	return *stage.E2E.MeanSeconds, true
}

// responseTimeParts are the parts a change reports, by how kvOffloadChange
// names them. End to end is the client's own mean, the split's e2e, so it is
// there when the server's phases are not.
var responseTimeParts = []struct {
	into    func(*spec.KvOffloadChange) *spec.ChangeInterval
	of      stagePart
	missing string
}{
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.E2E }, e2eMean, "mean end-to-end time"},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Queue }, splitPart(func(s spec.ResponseTimeSplit) float64 { return s.QueueMeanSeconds }), splitMissing},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Prefill }, splitPart(func(s spec.ResponseTimeSplit) float64 { return s.PrefillMeanSeconds }), splitMissing},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Decode }, splitPart(func(s spec.ResponseTimeSplit) float64 { return s.DecodeMeanSeconds }), splitMissing},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Other }, splitPart(func(s spec.ResponseTimeSplit) float64 { return s.OtherMeanSeconds }), splitMissing},
}

// kvOffloadChanges is what each configuration with a KV offload layer changed
// in mean response time against its baseline, the configuration with the same
// knobs apart from the layer's and no layer, at the reference stage; nil when
// there is no reference stage or no such pair.
func kvOffloadChanges(configurations []configuration, reference *int) ([]spec.KvOffloadChange, error) {
	if reference == nil {
		return nil, nil
	}
	baselines := map[string]configuration{}
	withLayer := []configuration{}
	for _, config := range configurations {
		layer, ok := config.knobs[KVOffloadKnob]
		if !ok {
			return nil, nil // the layer does not vary
		}
		if layer == kvOffloadNone {
			// Configurations without a layer that differ only in a layer knob (a declared
			// lmcache.* knob, which does nothing without one) ran the same thing: one
			// baseline with all their runs, under the first one's id.
			key := withoutKVOffloadKnobs(config.knobs)
			if earlier, ok := baselines[key]; ok {
				config = configuration{id: earlier.id, knobs: earlier.knobs, runs: append(slices.Clone(earlier.runs), config.runs...)}
			}
			baselines[key] = config
		} else {
			withLayer = append(withLayer, config)
		}
	}
	var changes []spec.KvOffloadChange
	baselineSides := map[string]side{} // read once each, however many configurations share it
	for _, config := range withLayer {
		baseline, ok := baselines[withoutKVOffloadKnobs(config.knobs)]
		if !ok {
			continue
		}
		change := spec.KvOffloadChange{ConfigurationId: config.id, BaselineConfigurationId: baseline.id}
		for _, part := range responseTimeParts {
			*part.into(&change) = meanChange(config.runs, baseline.runs, *reference, part.of, part.missing)
		}
		change.SloMaxRps = runsChange(config.runs, baseline.runs, uncensored(sloMax))
		change.SloMaxConcurrency = runsChange(config.runs, baseline.runs, uncensored(sloMaxConcurrency))
		without, ok := baselineSides[baseline.id]
		if !ok {
			var err error
			if without, err = readSide(baseline.runs, *reference); err != nil {
				return nil, err
			}
			baselineSides[baseline.id] = without
		}
		with, err := readSide(config.runs, *reference)
		if err != nil {
			return nil, err
		}
		change.PairedTtft, change.PairedE2E = pairedChanges(with, without)
		changes = append(changes, change)
	}
	return changes, nil
}

// indexMeans is each request index's mean of one latency over the runs of a
// side that sent it at a stage, as a running sum and count.
type indexMeans map[int64]struct{ sum, count float64 }

func (means indexMeans) add(index int64, value *float64) {
	if value == nil {
		return
	}
	mean := means[index]
	mean.sum, mean.count = mean.sum+*value, mean.count+1
	means[index] = mean
}

// side is one side of a pairing: per-index TTFT and end-to-end means, or the
// reason the side cannot pair.
type side struct {
	ttft, e2e indexMeans
	reason    string
}

// readSide reads the runs' requests at a stage once; a reason when a run has
// no records or numbers none.
func readSide(runs []Run, stageIndex int) (side, error) {
	ttft, e2e := indexMeans{}, indexMeans{}
	for _, run := range runs {
		if run.Requests == nil {
			return side{reason: fmt.Sprintf("run %s has no request records", run.ID)}, nil
		}
		requests, err := run.Requests(stageIndex)
		if err != nil {
			return side{}, fmt.Errorf("run %s: %w", run.ID, err)
		}
		numbered := false
		for _, request := range requests {
			if request.Index == nil {
				continue
			}
			numbered = true
			ttft.add(*request.Index, request.TTFT)
			e2e.add(*request.Index, request.E2E)
		}
		if !numbered && len(requests) > 0 {
			return side{reason: fmt.Sprintf("run %s does not number its requests", run.ID)}, nil
		}
	}
	return side{ttft: ttft, e2e: e2e}, nil
}

// pairedChanges are the paired TTFT and end-to-end differences of one side
// against the other.
func pairedChanges(with, without side) (ttft, e2e spec.PairedDifference) {
	if reason := cmp.Or(with.reason, without.reason); reason != "" {
		unavailable := spec.PairedDifference{UnavailableReason: &reason}
		return unavailable, unavailable
	}
	return pairedDifference(with.ttft, without.ttft), pairedDifference(with.e2e, without.e2e)
}

// pairedDifference is the mean of mean(with) - mean(without) over the indices
// both sides have, with a Student t 95% interval over those pairs, in index
// order so the sum is reproducible.
func pairedDifference(with, without indexMeans) spec.PairedDifference {
	var differences []float64
	for _, index := range slices.Sorted(maps.Keys(with)) {
		if other, ok := without[index]; ok {
			differences = append(differences, with[index].sum/with[index].count-other.sum/other.count)
		}
	}
	if len(differences) < 2 {
		reason := fmt.Sprintf("%d request indices pair; two are needed", len(differences))
		return spec.PairedDifference{Pairs: len(differences), UnavailableReason: &reason}
	}
	mean := aggregate.Mean(differences)
	half := studentT975(len(differences)-1) * standardDeviation(differences, mean) / math.Sqrt(float64(len(differences)))
	low, high := mean-half, mean+half
	return spec.PairedDifference{Value: &mean, CiLow: &low, CiHigh: &high, Pairs: len(differences)}
}

// withoutKVOffloadKnobs is the key of the knobs that are not the KV offload
// layer's, which a configuration and its baseline share.
func withoutKVOffloadKnobs(knobs spec.RunSpecKnobs) string {
	rest := spec.RunSpecKnobs{}
	for name, value := range knobs {
		if !isKVOffloadKnob(name) {
			rest[name] = value
		}
	}
	return canonical(rest)
}

// meanChange is the runs' mean of a response time part at a stage minus the
// baseline runs' mean, with a Welch 95% interval when each side has two runs
// or more; unavailable, naming what is missing, when a run has no such part.
func meanChange(runs, baseline []Run, stageIndex int, part stagePart, missing string) spec.ChangeInterval {
	return runsChange(runs, baseline, func(run Run) (float64, string) {
		stage, ok := stageAggregate(run, stageIndex)
		value, has := part(stage)
		if !ok || !has {
			return 0, fmt.Sprintf("no %s at stage %d", missing, stageIndex)
		}
		return value, ""
	})
}

// uncensored is a capacity value, unavailable for a run that held its SLOs at
// every stage: its capacity is only a lower bound, and a change of means
// against a lower bound has no direction to trust.
func uncensored(of perRunValue) perRunValue {
	return func(run Run) (float64, string) {
		if isCensored(run) {
			return 0, "it held the SLOs at every stage, so its capacity is only a lower bound"
		}
		return of(run)
	}
}

// sloMaxConcurrency is the mean number of requests in flight at the highest
// valid stage where every SLO held, by Little's law: its achieved rate times
// its mean end-to-end time. It is that measured stage's, not the interpolated
// SLO-max rate's, which no stage ran at.
func sloMaxConcurrency(run Run) (float64, string) {
	sloMax := run.Analysis.Capacity.SloMax
	if sloMax == nil {
		return 0, "no stage is valid and meets the SLOs, so there is no SLO-max"
	}
	stage, ok := stageAggregate(run, sloMax.ValidStageIndex)
	mean, has := e2eMean(stage)
	if !ok || !has {
		return 0, fmt.Sprintf("no mean end-to-end time at stage %d", sloMax.ValidStageIndex)
	}
	return stage.AchievedRps * mean, ""
}

// runsChange is the change of a per-run value, unavailable with the first
// run's reason, as acrossRepeats words it, when a run has none.
func runsChange(runs, baseline []Run, of perRunValue) spec.ChangeInterval {
	change := spec.ChangeInterval{Samples: len(runs), BaselineSamples: len(baseline)}
	values := func(runs []Run) ([]float64, string) {
		out := make([]float64, 0, len(runs))
		for _, run := range runs {
			value, reason := of(run)
			if reason != "" {
				return nil, fmt.Sprintf("run %s: %s", run.ID, reason)
			}
			out = append(out, value)
		}
		return out, ""
	}
	with, reason := values(runs)
	if reason == "" {
		var without []float64
		if without, reason = values(baseline); reason == "" {
			return welchChange(change, with, without)
		}
	}
	change.UnavailableReason = &reason
	return change
}

// welchRounding keeps a whole Welch-Satterthwaite figure that floating point
// put a hair below it (1.9999999 for 2) from losing a degree of freedom.
const welchRounding = 1e-9

// welchChange fills change with mean(with) - mean(without) and, with two
// values or more on each side, Welch's 95% interval.
func welchChange(change spec.ChangeInterval, with, without []float64) spec.ChangeInterval {
	meanWith, meanWithout := aggregate.Mean(with), aggregate.Mean(without)
	difference := meanWith - meanWithout
	change.Value = &difference
	method := spec.IntervalMethodSingleSample
	change.Method = &method
	if len(with) < 2 || len(without) < 2 {
		return change
	}
	varianceWith := math.Pow(standardDeviation(with, meanWith), 2) / float64(len(with))
	varianceWithout := math.Pow(standardDeviation(without, meanWithout), 2) / float64(len(without))
	standardError := math.Sqrt(varianceWith + varianceWithout)
	low, high := difference, difference // no spread on either side: no doubt either
	if standardError > 0 {
		// Welch-Satterthwaite degrees of freedom, rounded down so the interval errs wide;
		// the floor of 1 keeps studentT975 in its table.
		satterthwaite := math.Pow(standardError, 4) /
			(varianceWith*varianceWith/float64(len(with)-1) + varianceWithout*varianceWithout/float64(len(without)-1))
		half := studentT975(max(int(math.Floor(satterthwaite+welchRounding)), 1)) * standardError
		low, high = difference-half, difference+half
	}
	method = spec.IntervalMethodRepeats
	change.CiLow, change.CiHigh, change.Method = &low, &high, &method
	return change
}
