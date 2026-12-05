package analyze

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/compare"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/storage"
	"github.com/servtuner/servtuner/bench/internal/validate"
)

// ErrNotAnalysed is returned for a bundle with no analysis.json.
var ErrNotAnalysed = errors.New("the bundle has no analysis.json: run servtuner analyze on it first")

// LoadComparisonRun reads what the experiment comparison needs from an analysed bundle directory: the manifest's run id, the
// resolved RunSpec, analysis.json, capacity_model.json, the snapshot's KV offload layer and whether phases.json says it
// primed, when present, and the
// request records, read one stage at a time only when a latency objective
// asks for them.
func LoadComparisonRun(ctx context.Context, bundleDir string) (compare.Run, error) {
	store := storage.NewFileStore(bundleDir)
	manifest, err := readDocument[spec.Manifest](ctx, store, bundle.ManifestJSON, spec.SchemaManifest)
	if err != nil {
		return compare.Run{}, err
	}
	runSpec, err := readDocument[spec.RunSpec](ctx, store, bundle.ResolvedSpecJSON, spec.SchemaRunSpec)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return compare.Run{}, err
		}
		return compare.Run{}, validate.WrapParseError(err)
	}
	analysis, err := readDocument[spec.AnalysisResult](ctx, store, bundle.AnalysisJSON, spec.SchemaAnalysis)
	if errors.Is(err, storage.ErrNotFound) {
		return compare.Run{}, ErrNotAnalysed
	}
	if err != nil {
		return compare.Run{}, err
	}
	model, err := readOptionalDocument[spec.RunCapacityModel](ctx, store, bundle.CapacityModelJSON, spec.SchemaCapacityModel)
	if err != nil {
		return compare.Run{}, err
	}
	// The snapshot only names the KV offload layer: one that cannot be read
	// leaves the RunSpec's target.kv_offload to say, and never fails a
	// comparison that did not need it before.
	snapshot, err := readOptionalDocument[spec.TargetSnapshot](ctx, store, bundle.SnapshotPreJSON, spec.SchemaTargetSnapshot)
	if err != nil {
		snapshot = nil
	}
	// phases.json records priming only when the run primed; a run that cannot
	// say leaves the RunSpec to decide.
	var primed *bool
	if phases, err := readOptionalDocument[spec.Phases](ctx, store, bundle.PhasesJSON, spec.SchemaPhases); err == nil && phases != nil {
		did := phases.Prime != nil && phases.Prime.Primed > 0
		primed = &did
	}
	records := ParquetRecords(bundleDir)
	requests := func(stageIndex int) ([]compare.Request, error) {
		rows, err := rowsOfStage(records, stageIndex)
		if err != nil {
			return nil, fmt.Errorf("stage %d: %w", stageIndex, err)
		}
		out := make([]compare.Request, 0, len(rows))
		for _, row := range rows {
			out = append(out, ComparisonRequest(row))
		}
		return out, nil
	}
	return compare.Run{ID: manifest.RunId, Spec: runSpec, Analysis: analysis, Model: model, KVOffload: compare.SnapshotKVOffload(snapshot), Primed: primed, Requests: requests}, nil
}

// ComparisonRequest is what a comparison reads of a request record. A failed
// request has no latency, as in the stage's own statistics, even when its
// stream broke after the first token.
func ComparisonRequest(row engine.RequestRow) compare.Request {
	request := compare.Request{Index: row.RequestIndex}
	if aggregate.IsFailedRequest(row) {
		return request
	}
	if value, ok := aggregate.TTFT(row); ok {
		request.TTFT = &value
	}
	if e2e := row.E2ESeconds; !math.IsNaN(e2e) && !math.IsInf(e2e, 0) {
		request.E2E = &e2e
	}
	return request
}
