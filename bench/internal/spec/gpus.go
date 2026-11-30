package spec

import (
	"cmp"
	_ "embed"
	"fmt"
	"math"
	"slices"
	"strings"
)

// gpusFile is a copy of schema/gpus.yaml made by `just gen`, because go:embed cannot reach
// outside this module. It is generated, never edited.
//
//go:embed gpus.yaml
var gpusFile []byte

// hintRateStep rounds a scaled start rate: finer than a quarter of a request a second says more
// than a rough starting point knows.
const hintRateStep = 0.25

// LoadGpuCatalog returns the embedded GPU catalog, validated against its schema, every id
// unique and every product name in one class only (names compare ignoring case, as the fit
// estimate matches them).
func LoadGpuCatalog() (GpuCatalog, error) {
	asJSON, err := ToJSON(gpusFile)
	if err != nil {
		return GpuCatalog{}, fmt.Errorf("gpus.yaml: %w", err)
	}
	catalog, err := Parse[GpuCatalog](SchemaGpuCatalog, asJSON)
	if err != nil {
		return GpuCatalog{}, fmt.Errorf("gpus.yaml: %w", err)
	}
	seen := map[string]bool{}
	named := map[string]string{}
	for _, gpu := range catalog.Gpus {
		if seen[gpu.Id] {
			return GpuCatalog{}, fmt.Errorf("gpus.yaml: class %s is listed twice", gpu.Id)
		}
		seen[gpu.Id] = true
		for _, name := range gpu.ProductNames {
			if other, taken := named[strings.ToLower(name)]; taken {
				return GpuCatalog{}, fmt.Errorf("gpus.yaml: product name %s is in %s and %s", name, other, gpu.Id)
			}
			named[strings.ToLower(name)] = gpu.Id
		}
	}
	return catalog, nil
}

// WorkloadPresetsWithHints returns the presets with a start rate for every catalog class: the
// preset's own where it gives one, else one read off the classes it gives by memory bandwidth
// (decode is bandwidth-bound) and marked scaled_from. Between two given classes the rate is
// interpolated on a log scale; beyond the slowest or fastest it is proportional to bandwidth.
// So rates rise with bandwidth and agree with the preset's own, which are themselves rough
// (some were measured on small models). A preset class the catalog does not know is an error.
func WorkloadPresetsWithHints() ([]WorkloadPreset, error) {
	presets, err := WorkloadPresets()
	if err != nil {
		return nil, err
	}
	catalog, err := LoadGpuCatalog()
	if err != nil {
		return nil, err
	}
	bandwidth := map[string]float64{}
	for _, gpu := range catalog.Gpus {
		bandwidth[gpu.Id] = gpu.MemoryBandwidthGbps
	}
	for i, preset := range presets {
		given := slices.Clone(preset.RpsHint)
		for _, hint := range given {
			if _, known := bandwidth[hint.GpuClass]; !known {
				return nil, fmt.Errorf("preset %s@%d: gpu_class %s is not in gpus.yaml", preset.Name, preset.Version, hint.GpuClass)
			}
		}
		if len(given) == 0 {
			continue // nothing to read a rate from
		}
		slices.SortFunc(given, func(a, b RpsHint) int { return cmp.Compare(bandwidth[a.GpuClass], bandwidth[b.GpuClass]) })
		for _, gpu := range catalog.Gpus {
			if slices.ContainsFunc(given, func(hint RpsHint) bool { return hint.GpuClass == gpu.Id }) {
				continue
			}
			scaled, from := rateAt(given, bandwidth, gpu.MemoryBandwidthGbps)
			rate := math.Max(hintRateStep, math.Round(scaled/hintRateStep)*hintRateStep)
			presets[i].RpsHint = append(presets[i].RpsHint, RpsHint{GpuClass: gpu.Id, StartRps: rate, ScaledFrom: &from})
		}
	}
	return presets, nil
}

// rateAt reads a start rate off the given hints (sorted by bandwidth) at a bandwidth, and names
// the classes it came from.
func rateAt(given []RpsHint, bandwidth map[string]float64, at float64) (float64, string) {
	first, last := given[0], given[len(given)-1]
	if at <= bandwidth[first.GpuClass] {
		return first.StartRps * at / bandwidth[first.GpuClass], first.GpuClass
	}
	if at >= bandwidth[last.GpuClass] {
		return last.StartRps * at / bandwidth[last.GpuClass], last.GpuClass
	}
	for i := 1; i < len(given); i++ {
		low, high := given[i-1], given[i]
		lowBandwidth, highBandwidth := bandwidth[low.GpuClass], bandwidth[high.GpuClass]
		if at > highBandwidth {
			continue
		}
		// Where at sits between the two, on a log scale, and the rate the same way.
		share := math.Log(at/lowBandwidth) / math.Log(highBandwidth/lowBandwidth)
		return low.StartRps * math.Pow(high.StartRps/low.StartRps, share), low.GpuClass + " and " + high.GpuClass
	}
	return last.StartRps, last.GpuClass // unreachable: at is within the given range
}
