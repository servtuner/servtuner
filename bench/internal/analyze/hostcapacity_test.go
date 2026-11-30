package analyze_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/analyze/analyzetest"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// outsideKubernetes analyzes a scenario with no Kubernetes snapshot and no target.workload (a target
// outside a cluster), after setting its target's type and declared hardware (nil: none).
func outsideKubernetes(t *testing.T, targetType string, hardware map[string]any) spec.AnalysisResult {
	return uncounted(t, targetType, hardware, false)
}

// uncounted analyzes a scenario whose replicas cannot be counted (no snapshot), with its target's
// type and declared hardware set, and target.workload kept (inKubernetes) or removed.
func uncounted(t *testing.T, targetType string, hardware map[string]any, inKubernetes bool) spec.AnalysisResult {
	t.Helper()
	scenario := analyzetest.ScenarioNamed("send-lag-high")
	scenario.Pre, scenario.Post = nil, nil
	dir := writeScenario(t, scenario)
	path := filepath.Join(dir, bundle.ResolvedSpecJSON)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	target := document["target"].(map[string]any)
	target["type"] = targetType
	if !inKubernetes {
		delete(target, "workload")
	}
	if hardware != nil {
		target["hardware"] = hardware
	}
	raw, _ = json.Marshal(document)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := analyze.AnalyzeBundle(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if result.Capacity.SloMax == nil {
		t.Fatal("the scenario needs an SLO-max")
	}
	return result
}

// A host target has no Kubernetes workload to count replicas from: with its machine
// declared in target.hardware it is one replica holding the declared GPUs, so its SLO-max divides
// per replica and per GPU like a cluster run's.
func TestADeclaredHostIsOneReplicaWithItsGPUs(t *testing.T) {
	with := outsideKubernetes(t, "openai-compatible", map[string]any{
		"host": "gpu-box", "accelerator": "NVIDIA GeForce RTX 3070", "gpu_count": 2,
	})
	per := with.Capacity.PerReplica
	if per == nil || per.ReadyReplicas != 1 || per.TotalGpus == nil || *per.TotalGpus != 2 {
		t.Fatalf("per replica = %+v", per)
	}
	if want := with.Capacity.SloMax.Rps; per.RpsPerReplica != want || *per.RpsPerGpu != want/2 {
		t.Errorf("rps per replica %v, per GPU %v; SLO-max %v", per.RpsPerReplica, *per.RpsPerGpu, want)
	}
}

// An endpoint that is not a model server (an API, a router outside Kubernetes) may scale out behind
// it, so with no replica count and no declared machine its SLO-max is not divided per replica.
func TestAnUndeclaredEndpointHasNoPerReplicaCapacity(t *testing.T) {
	if per := outsideKubernetes(t, "openai-compatible", nil).Capacity.PerReplica; per != nil {
		t.Errorf("per replica = %+v, want none", per)
	}
}

// A model server outside Kubernetes is one server even with no declared machine: servtuner sizes
// model servers on a single server, so its SLO-max is that server's (no GPUs counted).
func TestAModelServerOutsideKubernetesIsOneServer(t *testing.T) {
	for _, targetType := range []string{"vllm", "sglang"} {
		t.Run(targetType, func(t *testing.T) {
			result := outsideKubernetes(t, targetType, nil)
			per := result.Capacity.PerReplica
			if per == nil || per.ReadyReplicas != 1 || per.RpsPerReplica != result.Capacity.SloMax.Rps {
				t.Fatalf("per replica = %+v; SLO-max %v", per, result.Capacity.SloMax.Rps)
			}
			if per.TotalGpus != nil {
				t.Errorf("total GPUs = %v, want none (no machine declared)", *per.TotalGpus)
			}
		})
	}
}

// A model server named in Kubernetes (target.workload) whose replicas could not be counted is not
// assumed to be one server: its SLO-max may be several replicas', so it is not divided.
func TestAModelServerInKubernetesWithUncountedReplicasIsNotAssumedOne(t *testing.T) {
	if per := uncounted(t, "vllm", nil, true).Capacity.PerReplica; per != nil {
		t.Errorf("per replica = %+v, want none", per)
	}
}
