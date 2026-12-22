package plan

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

const workload = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func float(value float64) *float64 { return &value }

// model has two replicas and three usable stages per replica: TTFT p95 rises
// 0.2s → 0.4s → 0.8s at 50 → 100 → 150 RPS per replica.
func model() spec.RunCapacityModel {
	stage := func(index int, rps, ttft float64) spec.ModelStage {
		return spec.ModelStage{StageIndex: index, RpsPerReplica: rps, IsUsable: true,
			TtftSeconds: &spec.LatencyPoint{P95: float(ttft), P99: float(ttft * 1.5)}, E2ESeconds: &spec.LatencyPoint{P95: float(ttft + 1)}}
	}
	return spec.RunCapacityModel{
		AnalyzerVersion: "test", RunId: "run-1", ReadyReplicas: 2,
		Identity:   spec.ModelIdentity{TargetType: spec.TargetTypeBifrost, WorkloadHash: workload, ArrivalProcess: spec.PacingPoisson, QualityGrade: spec.QualityGradeGood, Knobs: spec.ModelIdentityKnobs{}},
		Stages:     []spec.ModelStage{stage(0, 50, 0.2), stage(1, 100, 0.4), stage(2, 150, 0.8)},
		PerReplica: &spec.ModelPerReplica{CpuRequestCores: 0.5, MemoryRequestBytes: 268435456}, // 256 MiB
		Queueing:   &spec.ModelQueueing{WMeanSeconds: 1, WP99Seconds: 2, Cv: 0.3},
		ScaleOut:   spec.RunCapacityModelScaleOut{ReplicaCounts: []int{2}},
	}
}

func request(t *testing.T, raw string) spec.PlanRequest {
	t.Helper()
	parsed, err := spec.Parse[spec.PlanRequest](spec.SchemaPlanRequest, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func makePlan(t *testing.T, raw string, models ...spec.RunCapacityModel) spec.Plan {
	t.Helper()
	if len(models) == 0 {
		models = []spec.RunCapacityModel{model()}
	}
	result, err := Make(request(t, raw), models, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(result)
	if err := spec.Validate(spec.SchemaPlan, encoded); err != nil {
		t.Fatalf("plan.json is invalid: %v\n%s", err, encoded)
	}
	return result
}

func TestTheSLOMaxIsInterpolatedBetweenMeasuredStages(t *testing.T) {
	// TTFT 0.5s lies a quarter of the way from 0.4s (100 RPS) to 0.8s (150 RPS).
	tier := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "500ms"}}`).Tiers[0]
	if math.Abs(*tier.RpsPerReplica-112.5) > 1e-9 || !*tier.IsInterpolated || *tier.LimitingSlo != "ttft_p95" {
		t.Errorf("tier = %+v", tier)
	}
	// 400 / (112.5 × 0.8) = 4.44, so 5 replicas.
	if *tier.ReplicasPeak != 5 || tier.Confidence != spec.PlanTierConfidenceLow {
		t.Errorf("replicas %d, confidence %s", *tier.ReplicasPeak, tier.Confidence)
	}
}

func TestADifferentSLOThanTheRunUsedIsPlannedFromTheCurves(t *testing.T) {
	// p99 is 1.5 × p95: 0.3s, 0.6s, 1.2s. A 0.6s p99 holds at 100 exactly.
	tier := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p99": "600ms"}}`).Tiers[0]
	if math.Abs(*tier.RpsPerReplica-100) > 1e-9 {
		t.Errorf("rps per replica = %v", *tier.RpsPerReplica)
	}
}

func TestAnSLOStricterThanTheLightestStageIsBlocked(t *testing.T) {
	plan := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "100ms"}}`)
	tier := plan.Tiers[0]
	if !tier.IsBlocked || !strings.Contains(*tier.BlockedReason, "lighter stage") || plan.Checks[0].Status != spec.PlanCheckStatusBlocked {
		t.Errorf("tier = %+v, checks %+v", tier, plan.Checks)
	}
}

func TestAnSLOLooserThanEveryStageIsAFloor(t *testing.T) {
	tier := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`).Tiers[0]
	if *tier.RpsPerReplica != 150 || *tier.IsInterpolated || len(tier.Warnings) != 1 || !strings.Contains(tier.Warnings[0], "is a floor") {
		t.Errorf("tier = %+v", tier)
	}
}

// A stage where the target fell behind is not usable, but it is where the run's
// ladder ended: the SLO-max is bracketed by it, not a floor.
// A plan counts failed requests as the runs' own SLO-max does: over 1% misses, unless it says otherwise.
func TestFailuresLimitAPlanThatStatesNoErrorRate(t *testing.T) {
	failing := model()
	failing.Stages[1].ErrorRate, failing.Stages[2].ErrorRate = 0.5, 0.5
	tier := makePlan(t, `{"peak_rps": 40, "slos": {"ttft_p95": "5s"}}`, failing).Tiers[0]
	if *tier.RpsPerReplica >= 52 || *tier.LimitingSlo != "max_error_rate" {
		t.Errorf("tier = %+v", tier)
	}
	tolerant := makePlan(t, `{"peak_rps": 40, "slos": {"ttft_p95": "5s", "max_error_rate": 0.6}}`, failing).Tiers[0]
	if *tolerant.RpsPerReplica != 150 {
		t.Errorf("with a 60%% bound: %v", *tolerant.RpsPerReplica)
	}
}

func TestASaturatedStageEndsTheLadder(t *testing.T) {
	saturated := true
	for name, c := range map[string]struct {
		rps, ttft, want float64
	}{
		// TTFT 0.5s lies 1/16 of the way from 0.4s (100 RPS) to 2s (150 RPS).
		"past the SLO":              {150, 2, 103.125},
		"within the SLO":            {150, 0.45, 100},
		"served less than the last": {90, 2, 100},
	} {
		m := model()
		m.Stages[2] = spec.ModelStage{StageIndex: 2, RpsPerReplica: c.rps, IsTargetSaturated: &saturated, TtftSeconds: &spec.LatencyPoint{P95: float(c.ttft)}}
		result := makePlan(t, `{"peak_rps": 150, "slos": {"ttft_p95": "500ms"}}`, m)
		tier := result.Tiers[0]
		if math.Abs(*tier.RpsPerReplica-c.want) > 1e-9 {
			t.Errorf("%s: %v RPS per replica, want %v", name, *tier.RpsPerReplica, c.want)
		}
		if text := strings.Join(tier.Warnings, " "); strings.Contains(text, "No measured stage failed") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// Two stages at one rate, the second past the SLO: the answer is that rate,
// found between the two like any other crossing.
func TestAnSLOCrossedWithinOneRateIsStillInterpolated(t *testing.T) {
	m := model()
	m.Stages[2].RpsPerReplica = m.Stages[1].RpsPerReplica
	tier := makePlan(t, `{"peak_rps": 150, "slos": {"ttft_p95": "500ms"}}`, m).Tiers[0]
	if *tier.RpsPerReplica != 100 || !*tier.IsInterpolated || tier.Confidence != spec.PlanTierConfidenceLow {
		t.Errorf("tier = %+v", tier)
	}
}

func TestAvailabilitySpareAndZones(t *testing.T) {
	// 400 / (150 × 0.8) = 3.33 → 4, + 1 spare = 5, rounded to 3 zones = 6.
	tier := makePlan(t, `{"peak_rps": 400, "baseline_rps": 30, "slos": {"ttft_p95": "5s"}, "availability": {"spare": true, "zones": 3}}`).Tiers[0]
	if *tier.ReplicasPeak != 6 {
		t.Errorf("peak replicas = %d", *tier.ReplicasPeak)
	}
	// Baseline: max(2 min, 1 + 1 spare) = 2 → 3 zones = 3, which is the HPA minimum.
	if *tier.ReplicasBaseline != 3 || tier.Hpa.MinReplicas != 3 || tier.Hpa.MaxReplicas != 6 {
		t.Errorf("baseline %d, hpa %+v", *tier.ReplicasBaseline, tier.Hpa)
	}
	if tier.Totals.CpuRequestCores != 3 || tier.Totals.MemoryRequestBytes != 6*(1<<28) {
		t.Errorf("totals = %+v", tier.Totals)
	}
	if len(tier.Sensitivity) != 3 || tier.Sensitivity[2].Rps != 800 || tier.Sensitivity[2].Replicas != 9 {
		t.Errorf("sensitivity = %+v", tier.Sensitivity)
	}
}

func TestPinningTooFewReplicasIsBlockedByGuardRailOne(t *testing.T) {
	plan := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}, "overrides": [{"node": "bifrost.replicas_peak", "kind": "pin", "value": 2}]}`)
	tier := plan.Tiers[0]
	if !tier.IsBlocked || *tier.ReplicasPeak != 2 {
		t.Fatalf("tier = %+v", tier)
	}
	var statuses []string
	for _, check := range plan.Checks {
		statuses = append(statuses, string(check.Status))
	}
	if joined := strings.Join(statuses, ","); !strings.Contains(joined, "blocked") || !strings.Contains(joined, "violates_measured") {
		t.Errorf("checks = %+v", plan.Checks)
	}
}

func TestAParameterOverrideFlowsThroughEveryNumber(t *testing.T) {
	base := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`).Tiers[0]
	tuned := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}, "overrides": [{"node": "bifrost.h_rep", "kind": "parameter", "value": 0}]}`).Tiers[0]
	// No headroom: 400 / 150 = 2.67 → 3 replicas instead of 4.
	if *base.ReplicasPeak != 4 || *tuned.ReplicasPeak != 3 || *tuned.UtilizationAtPeak <= *base.UtilizationAtPeak {
		t.Errorf("base %d, tuned %d", *base.ReplicasPeak, *tuned.ReplicasPeak)
	}
}

func TestAHypotheticalInputLowersConfidence(t *testing.T) {
	tier := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}, "overrides": [{"node": "bifrost.w_mean", "kind": "hypothetical", "value": 3}]}`).Tiers[0]
	if tier.Confidence != spec.PlanTierConfidenceLow || tier.Queue.Concurrency <= 180 {
		t.Errorf("tier = %+v", tier)
	}
}

func TestModelsOfDifferentWorkloadsNeedAChoice(t *testing.T) {
	other := model()
	other.Identity.WorkloadHash = strings.Repeat("b", 64)
	if _, err := Make(request(t, `{"peak_rps": 1, "slos": {"ttft_p95": "5s"}}`), []spec.RunCapacityModel{model(), other}, nil, "test"); err == nil {
		t.Error("two workloads planned together")
	}
	if _, err := Make(request(t, `{"peak_rps": 1, "slos": {"ttft_p95": "5s"}, "workload_hash": "`+strings.Repeat("b", 64)+`"}`), []spec.RunCapacityModel{model()}, nil, "test"); err == nil {
		t.Error("a workload the model did not measure was planned")
	}
}

func TestUnusableAndReplicaLessModelsAreBlocked(t *testing.T) {
	unusable := model()
	unusable.Identity.QualityGrade = spec.QualityGradeUnusable
	unknown := model()
	unknown.ReadyReplicas = 0
	plan := makePlan(t, `{"peak_rps": 10, "slos": {"ttft_p95": "5s"}}`, unusable, unknown)
	if !plan.Tiers[0].IsBlocked || !plan.Tiers[1].IsBlocked {
		t.Errorf("tiers = %+v", plan.Tiers)
	}
}

func TestRenderingsReevaluate(t *testing.T) {
	plan := makePlan(t, `{"peak_rps": 400, "baseline_rps": 30, "slos": {"ttft_p95": "500ms"}, "availability": {"zones": 2}}`)
	for _, node := range plan.Derivation.Nodes {
		if node.Kind == spec.DerivationNodeKindDerived && (node.Rendered == nil || !strings.Contains(*node.Rendered, " = ")) {
			t.Errorf("%s has no rendering", node.Id)
		}
	}
}

// modelServer is the fixture's model as one vLLM server outside Kubernetes (one ready replica).
func modelServer() spec.RunCapacityModel {
	m := model()
	m.Identity.TargetType, m.ReadyReplicas, m.ScaleOut.ReplicaCounts = spec.TargetTypeVllm, 1, []int{1}
	return m
}

// A model server is planned as one server: no availability replicas, zones, HPA, sensitivity or
// totals (they would repeat its per-server requests), whatever the request asks.
func TestAModelServerIsPlannedAsOneServer(t *testing.T) {
	// 100 RPS at a TTFT p95 of 5 s: 150 RPS per server × (1 − 0.2) = 120 holds it.
	plan := makePlan(t, `{"peak_rps": 100, "baseline_rps": 30, "slos": {"ttft_p95": "5s"}, "availability": {"min_replicas": 3, "spare": true, "zones": 3}}`, modelServer())
	tier := plan.Tiers[0]
	if tier.IsBlocked || *tier.ReplicasPeak != 1 || tier.ReplicasBaseline != nil || tier.Hpa != nil || tier.Sensitivity != nil {
		t.Fatalf("tier = %+v", tier)
	}
	if tier.Totals != nil || tier.PerReplica == nil || tier.PerReplica.CpuRequestCores != 0.5 {
		t.Errorf("totals %+v, per server %+v: want no totals and the server's requests", tier.Totals, tier.PerReplica)
	}
	for _, scope := range tier.Scope {
		if strings.Contains(scope, "scale-out") {
			t.Errorf("one server carries no scale-out caveat: %q", scope)
		}
	}
	for _, node := range plan.Derivation.Nodes {
		if strings.HasSuffix(node.Id, "."+nodeMinimum) || strings.HasSuffix(node.Id, "."+nodeZones) || strings.HasSuffix(node.Id, "."+nodeSpare) {
			t.Errorf("availability node %s in a one-server plan", node.Id)
		}
	}
	if !hasCheck(plan.Checks, spec.PlanCheckStatusOk, "One server holds the peak") {
		t.Errorf("checks = %+v", plan.Checks)
	}
}

// When one model server does not hold the peak, the plan is blocked and says how many servers it
// would take and what one holds, rather than planning several copies of the model.
func TestAPeakBeyondOneModelServerIsBlocked(t *testing.T) {
	// 400 / (150 × 0.8) = 3.33 → 4 servers.
	plan := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`, modelServer())
	tier := plan.Tiers[0]
	if !tier.IsBlocked || *tier.ReplicasPeak != 1 {
		t.Fatalf("tier = %+v", tier)
	}
	if !hasCheck(plan.Checks, spec.PlanCheckStatusBlocked, "400 RPS takes 4 of these servers: one holds 120 RPS keeping 20% headroom") {
		t.Errorf("checks = %+v", plan.Checks)
	}
}

// The blocked check is a sentence: its rates keep the web UI's four digits, not a formula's six.
func TestTheBlockedCheckRoundsItsRates(t *testing.T) {
	// 400.12345 / (150 × 0.8) → 4 servers; the peak reads 400.1.
	plan := makePlan(t, `{"peak_rps": 400.12345, "slos": {"ttft_p95": "5s"}}`, modelServer())
	if !hasCheck(plan.Checks, spec.PlanCheckStatusBlocked, "400.1 RPS takes 4 of these servers: one holds 120 RPS") {
		t.Errorf("checks = %+v", plan.Checks)
	}
}

// A router keeps its replicas: the one-server rule is a model server's.
func TestARouterIsStillPlannedInReplicas(t *testing.T) {
	tier := makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`).Tiers[0]
	if tier.IsBlocked || *tier.ReplicasPeak != 4 || tier.Hpa == nil {
		t.Errorf("router tier = %+v", tier)
	}
}

func hasCheck(checks []spec.PlanCheck, status spec.PlanCheckStatus, prefix string) bool {
	for _, check := range checks {
		if check.Status == status && strings.HasPrefix(check.Text, prefix) {
			return true
		}
	}
	return false
}

// The planner's checks and reasons are shown as they are: they must not cite servtuner's own design
// notes ("Guard rail 4", "§2.11"), which a reader of the planner does not have.
func TestPlanTextCitesNoInternalNotes(t *testing.T) {
	internal := regexp.MustCompile(`§|\bGuard rails?\b|\bRule [A-Z]\b|\bANALYSIS\b`)
	degraded, unusable := model(), model()
	degraded.Identity.QualityGrade, unusable.Identity.QualityGrade = spec.QualityGradeDegraded, spec.QualityGradeUnusable
	unusable.RunId, unusable.Identity.Knobs = "run-2", spec.ModelIdentityKnobs{"x": 1}
	for _, plan := range []spec.Plan{
		makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`, degraded),
		makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`, unusable),
		makePlan(t, `{"peak_rps": 400, "slos": {"ttft_p95": "5s"}}`, modelServer()),
	} {
		for _, check := range plan.Checks {
			if internal.MatchString(check.Text) {
				t.Errorf("check cites an internal note: %q", check.Text)
			}
		}
		for _, tier := range plan.Tiers {
			if tier.BlockedReason != nil && internal.MatchString(*tier.BlockedReason) {
				t.Errorf("blocked reason cites an internal note: %q", *tier.BlockedReason)
			}
		}
	}
}

// A one-server plan renders for people and as values: no HPA row or key, one replica with its requests.
func TestAOneServerPlanRenders(t *testing.T) {
	raw := `{"peak_rps": 100, "slos": {"ttft_p95": "5s"}}`
	plan := makePlan(t, raw, modelServer())
	markdown := string(RenderMarkdown(request(t, raw), plan))
	if !strings.Contains(markdown, "| SLO-max of the server | 150 RPS |") || !strings.Contains(markdown, "on one server") {
		t.Errorf("markdown:\n%s", markdown)
	}
	for _, absent := range []string{"HPA", "Replicas at peak", "Requests in total"} {
		if strings.Contains(markdown, absent) {
			t.Errorf("markdown has %q:\n%s", absent, markdown)
		}
	}
	values, err := RenderValues(request(t, raw), plan)
	if err != nil {
		t.Fatal(err)
	}
	text := string(values)
	if !strings.Contains(text, "replicas: 1") || !strings.Contains(text, "cpu: 500m") || strings.Contains(text, "hpa:") {
		t.Errorf("values:\n%s", text)
	}
}
