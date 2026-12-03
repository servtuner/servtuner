package compare

import (
	"math"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// KV offload as a compared dimension. A run with LMCache and one without, on
// the same workload, model, GPU and SLOs, answer "what does KV offload do
// here?", so KV offload is a varied pseudo-knob like the server, never a
// reason the runs are not comparable. LMCache's own settings, as its frontend
// reported them, are varied knobs too, so two LMCache configurations are two
// configurations even when the RunSpecs declared no knobs.
const (
	// KVOffloadKnob names a run's KV offload layer ("lmcache"), or kvOffloadNone.
	KVOffloadKnob = "kv_offload"
	// kvOffloadNone is KVOffloadKnob's value for a run without one.
	kvOffloadNone = "none"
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
// have a layer and some another or none. An LMCache setting varies when every
// run with a layer reported it and the values differ: a run whose frontend was
// not read is unknown, not different, so it never splits repeats.
func kvOffloadKnobs(runs []Run) map[string]spec.RunSpecKnobs {
	candidates := make([]spec.RunSpecKnobs, len(runs))
	offloaded := 0
	for i, run := range runs {
		candidates[i] = candidateKVOffloadKnobs(run)
		if candidates[i][KVOffloadKnob] != kvOffloadNone {
			offloaded++
		}
	}
	varies := func(name string, among func(spec.RunSpecKnobs) bool) bool {
		values := map[string]bool{}
		for _, knobs := range candidates {
			if !among(knobs) {
				continue
			}
			value, ok := knobs[name]
			if !ok {
				return false
			}
			values[valueKey(value)] = true
		}
		return len(values) > 1
	}
	all := func(spec.RunSpecKnobs) bool { return true }
	withLayer := func(knobs spec.RunSpecKnobs) bool { return knobs[KVOffloadKnob] != kvOffloadNone }
	var names []string
	if varies(KVOffloadKnob, all) {
		names = append(names, KVOffloadKnob)
	}
	if offloaded > 0 {
		for _, name := range []string{kvOffloadMemoryTierKnob, kvOffloadChunkKnob, kvOffloadStorageKnob} {
			if varies(name, withLayer) {
				names = append(names, name)
			}
		}
	}
	result := map[string]spec.RunSpecKnobs{}
	for i, run := range runs {
		knobs := spec.RunSpecKnobs{}
		for _, name := range names {
			if value, ok := candidates[i][name]; ok {
				knobs[name] = value
			}
		}
		if len(knobs) > 0 {
			result[run.ID] = knobs
		}
	}
	return result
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

// sharesPrefixes reports whether the run's workload has shared prefixes:
// only then is there anything to prime.
func sharesPrefixes(run Run) bool {
	dataset := run.Spec.Workload.Dataset
	return dataset != nil && dataset.SharedPrefix != nil
}

// priming is how a run met its caches, as bench decides it (engine.PrimeCount):
// primed (each shared prefix sent once before the first stage), or a cold
// start (load.prime off, an engine that does not prime, or a sharded run).
func priming(run Run) string {
	if engine.PrimeCount(run.Spec) > 0 {
		return "primed"
	}
	return "cold start"
}
