package compare

import (
	"fmt"
	"math"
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

// responseTimeParts are the parts of a response time split that a change
// reports, by how kvOffloadChange names them.
var responseTimeParts = []struct {
	into func(*spec.KvOffloadChange) *spec.ChangeInterval
	of   func(spec.ResponseTimeSplit) float64
}{
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.E2E }, func(s spec.ResponseTimeSplit) float64 { return s.E2EMeanSeconds }},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Queue }, func(s spec.ResponseTimeSplit) float64 { return s.QueueMeanSeconds }},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Prefill }, func(s spec.ResponseTimeSplit) float64 { return s.PrefillMeanSeconds }},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Decode }, func(s spec.ResponseTimeSplit) float64 { return s.DecodeMeanSeconds }},
	{func(c *spec.KvOffloadChange) *spec.ChangeInterval { return &c.Other }, func(s spec.ResponseTimeSplit) float64 { return s.OtherMeanSeconds }},
}

// kvOffloadChanges is what each configuration with a KV offload layer changed
// in mean response time against its baseline, the configuration with the same
// knobs apart from the layer's and no layer, at the reference stage; nil when
// there is no reference stage or no such pair.
func kvOffloadChanges(configurations []configuration, reference *int) []spec.KvOffloadChange {
	if reference == nil {
		return nil
	}
	baselines := map[string]configuration{}
	withLayer := []configuration{}
	for _, config := range configurations {
		layer, ok := config.knobs[KVOffloadKnob]
		if !ok {
			return nil // the layer does not vary
		}
		if layer == kvOffloadNone {
			baselines[withoutKVOffloadKnobs(config.knobs)] = config
		} else {
			withLayer = append(withLayer, config)
		}
	}
	var changes []spec.KvOffloadChange
	for _, config := range withLayer {
		baseline, ok := baselines[withoutKVOffloadKnobs(config.knobs)]
		if !ok {
			continue
		}
		change := spec.KvOffloadChange{ConfigurationId: config.id, BaselineConfigurationId: baseline.id}
		for _, part := range responseTimeParts {
			*part.into(&change) = meanChange(config.runs, baseline.runs, *reference, part.of)
		}
		changes = append(changes, change)
	}
	return changes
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
// or more; unavailable when a run has no split there.
func meanChange(runs, baseline []Run, stageIndex int, part func(spec.ResponseTimeSplit) float64) spec.ChangeInterval {
	change := spec.ChangeInterval{Samples: len(runs), BaselineSamples: len(baseline)}
	values := func(runs []Run) ([]float64, string) {
		out := make([]float64, 0, len(runs))
		for _, run := range runs {
			stage, ok := stageAggregate(run, stageIndex)
			if !ok || stage.ResponseTimeSplit == nil {
				return nil, fmt.Sprintf("run %s has no response time split at stage %d", run.ID, stageIndex)
			}
			out = append(out, part(*stage.ResponseTimeSplit))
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
	// Welch-Satterthwaite degrees of freedom, rounded down so the interval errs wide; at
	// least the smaller side's runs minus one when both sides have no spread.
	degrees := min(len(with), len(without)) - 1
	if standardError > 0 {
		satterthwaite := math.Pow(standardError, 4) /
			(varianceWith*varianceWith/float64(len(with)-1) + varianceWithout*varianceWithout/float64(len(without)-1))
		degrees = max(int(math.Floor(satterthwaite+welchRounding)), 1)
	}
	half := studentT975(degrees) * standardError
	low, high := difference-half, difference+half
	method = spec.IntervalMethodRepeats
	change.CiLow, change.CiHigh, change.Method = &low, &high, &method
	return change
}
