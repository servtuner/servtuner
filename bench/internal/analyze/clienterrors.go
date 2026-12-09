package analyze

import (
	"fmt"
	"slices"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/analyze/sizing"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// RuleClientErrors is cross-target rule X2: requests failed at the client, whatever the target's
// own metrics say (or when nothing scraped them).
const RuleClientErrors = "X2"

// defaultErrorRateBound is the share of failed requests the rule tolerates when the RunSpec sets
// no max_error_rate SLO: 1%, the bound LiteLLM's L4 and the docs use.
const defaultErrorRateBound = 0.01

// errorRateBound is the share of failed requests a stage may have before X2 flags it: the run's
// max_error_rate SLO, else defaultErrorRateBound. analysis.json carries it so the web UI reads the
// same bound.
func errorRateBound(run input.Run) float64 {
	if slos := run.Spec.Slos; slos != nil && slos.MaxErrorRate != nil {
		return *slos.MaxErrorRate
	}
	return defaultErrorRateBound
}

// adviseClientErrors adds X2 for the stage with the highest client error rate, when that rate is
// above the run's max_error_rate SLO (or 1%), naming the error classes the client recorded, each
// with a message the server sent for it when there was one.
func adviseClientErrors(run input.Run, analysis spec.AnalysisResult, outputs *sizing.Outputs) {
	bound := errorRateBound(run)
	worst, worstRate := -1, 0.0
	for i, stage := range analysis.Stages {
		if stage.Requests == 0 {
			continue
		}
		if rate := float64(stage.Errors) / float64(stage.Requests); rate > bound && rate > worstRate {
			worst, worstRate = i, rate
		}
	}
	if worst < 0 {
		return
	}
	stage := analysis.Stages[worst]
	classes := slices.Clone(stage.ErrorsByClass)
	slices.SortFunc(classes, func(a, b spec.ErrorClassCount) int { return b.Count - a.Count })
	byClass := make([]string, len(classes))
	for i, class := range classes {
		byClass[i] = fmt.Sprintf("%s %d", class.ErrorClass, class.Count)
		if class.Sample != nil {
			byClass[i] += fmt.Sprintf(" (%q)", *class.Sample)
		}
	}
	text := fmt.Sprintf("%d of %d requests failed (%.1f%%, above the %s bound)", stage.Errors, stage.Requests, 100*worstRate, formatPercent(bound))
	if len(byClass) > 0 {
		text += ": " + strings.Join(byClass, ", ")
	}
	index := stage.StageIndex
	outputs.Recommendations.Recommendations = append(outputs.Recommendations.Recommendations, spec.Recommendation{
		Id: RuleClientErrors + "/target", Rule: RuleClientErrors, Target: serverTarget(run, outputs.Usage),
		Subject: spec.RecommendationSubject{Kind: spec.RecommendationSubjectKindAdvice, Name: "client_errors"},
		Tier:    spec.RecommendationTierDiagnostic, Confidence: spec.RecommendationConfidenceHigh,
		Evidence: []spec.RecommendationEvidence{{Text: text, StageIndex: &index}},
		Caveats:  []string{"Fix the failures before reading latency or sizing: a failed request's latency is not counted, so the percentiles describe only the requests that succeeded."},
	})
}

// formatPercent writes a ratio as a percentage with no trailing zeros ("1%", "0.5%").
func formatPercent(ratio float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", 100*ratio), "0"), ".") + "%"
}
