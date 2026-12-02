package engine

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func primeSpec(engineType spec.EngineType, prime spec.LoadPrime, prefix *spec.SharedPrefix) spec.RunSpec {
	return spec.RunSpec{
		Engine: spec.Engine{Type: engineType},
		Workload: spec.Workload{Dataset: &spec.Dataset{
			Type:         spec.DatasetTypeSynthetic,
			InputTokens:  spec.TokenDistribution{Mean: 600},
			OutputTokens: spec.TokenDistribution{Mean: 16},
			SharedPrefix: prefix,
		}},
		Load: spec.Load{
			Warmup: "30s",
			Prime:  prime,
			Stages: []spec.Stage{{Rate: 4, Duration: "60s"}, {Rate: 8, Duration: "60s"}},
		},
	}
}

// TestPlanPhasesPrimesSharedPrefixesAfterWarmup: with a shared prefix, the
// loadgen engine and load.prime auto, a priming phase sits between warmup and
// the first stage, of kind warmup, lasting groups / first stage rate.
func TestPlanPhasesPrimesSharedPrefixesAfterWarmup(t *testing.T) {
	phases, err := PlanPhases(primeSpec(spec.EngineTypeLoadgen, spec.LoadPrimeAuto, &spec.SharedPrefix{Tokens: 512, Groups: 10}))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, phase := range phases {
		names = append(names, phase.Name)
	}
	if len(phases) != 4 || names[0] != "warmup" || names[1] != PhaseNamePrime || names[2] != "stage-0" {
		t.Fatalf("phases %v, want warmup, prime, stage-0, stage-1", names)
	}
	prime := phases[1]
	if !prime.Prime || prime.Kind != spec.PhaseKindWarmup || prime.StageIndex != nil {
		t.Errorf("prime phase %+v, want a warmup-kind phase marked Prime", prime)
	}
	if want := 2500 * time.Millisecond; prime.Duration != want {
		t.Errorf("prime lasts %v, want 10 groups at 4/s = %v", prime.Duration, want)
	}
}

// TestPlanPhasesSkipsPriming: nothing to prime, priming turned off (a cold
// start), or an engine that builds its own prompts.
func TestPlanPhasesSkipsPriming(t *testing.T) {
	prefix := &spec.SharedPrefix{Tokens: 512, Groups: 10}
	for name, runSpec := range map[string]spec.RunSpec{
		"no shared prefix": primeSpec(spec.EngineTypeLoadgen, spec.LoadPrimeAuto, nil),
		"prime off":        primeSpec(spec.EngineTypeLoadgen, spec.LoadPrimeOff, prefix),
		"inference-perf":   primeSpec(spec.EngineTypeInferencePerf, spec.LoadPrimeAuto, prefix),
		"sharded":          shardedPrimeSpec(prefix),
	} {
		phases, err := PlanPhases(runSpec)
		if err != nil {
			t.Fatal(err)
		}
		for _, phase := range phases {
			if phase.Prime || phase.Name == PhaseNamePrime {
				t.Errorf("%s: planned a priming phase", name)
			}
		}
		if len(phases) != 3 {
			t.Errorf("%s: %d phases, want warmup and two stages", name, len(phases))
		}
	}
}

func shardedPrimeSpec(prefix *spec.SharedPrefix) spec.RunSpec {
	runSpec := primeSpec(spec.EngineTypeLoadgen, spec.LoadPrimeAuto, prefix)
	shards := 2
	runSpec.Engine.Shards = &shards
	return runSpec
}
