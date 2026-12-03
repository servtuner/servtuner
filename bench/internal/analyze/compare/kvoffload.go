package compare

import (
	"math"
	"strings"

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

// usesKVOffload reports whether any run has a KV offload layer: only then is
// it a dimension at all.
func usesKVOffload(runs []Run) bool {
	for _, run := range runs {
		if kvOffloadKind(run) != kvOffloadNone {
			return true
		}
	}
	return false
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

// addKVOffloadKnobs adds the KV offload pseudo-knobs to a run's knobs, never
// over a knob the RunSpec declared.
func addKVOffloadKnobs(knobs spec.RunSpecKnobs, run Run) {
	set := func(name string, value spec.KnobValue) {
		if _, declared := knobs[name]; !declared {
			knobs[name] = value
		}
	}
	set(KVOffloadKnob, kvOffloadKind(run))
	if run.KVOffload == nil || run.KVOffload.Server == nil {
		return
	}
	server := run.KVOffload.Server
	if tier := server.MemoryTier; tier != nil && tier.CapacityBytes > 0 {
		scale := math.Pow(10, memoryTierDecimals)
		set(kvOffloadMemoryTierKnob, math.Round(float64(tier.CapacityBytes)/gibibyte*scale)/scale)
	}
	if server.ChunkSizeTokens != nil {
		set(kvOffloadChunkKnob, float64(*server.ChunkSizeTokens)) // knob numbers are float64, as decoded JSON
	}
	if len(server.StorageTiers) > 0 {
		set(kvOffloadStorageKnob, strings.Join(server.StorageTiers, ","))
	}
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

// reusesKV reports whether the run's workload sends KV cache again (shared
// prefixes or conversations): only then does priming change what it measures.
func reusesKV(run Run) bool {
	workload := run.Spec.Workload
	return (workload.Dataset != nil && workload.Dataset.SharedPrefix != nil) || workload.Conversation != nil
}

// priming is how a run met its caches: primed (each shared prefix sent once
// before the first stage) or a cold start.
func priming(run Run) string {
	if run.Spec.Load.Prime == spec.LoadPrimeOff {
		return "cold start (load.prime off)"
	}
	return "primed (load.prime auto)"
}
