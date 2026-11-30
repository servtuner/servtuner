package spec

import (
	"math"
	"testing"
)

func TestTheGpuCatalogLoads(t *testing.T) {
	catalog, err := LoadGpuCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Gpus) < 15 {
		t.Errorf("%d classes: the catalog should cover the GPUs data centres run", len(catalog.Gpus))
	}
}

func TestRatesRiseWithBandwidth(t *testing.T) {
	catalog, err := LoadGpuCatalog()
	if err != nil {
		t.Fatal(err)
	}
	bandwidth := map[string]float64{}
	for _, gpu := range catalog.Gpus {
		bandwidth[gpu.Id] = gpu.MemoryBandwidthGbps
	}
	presets, err := WorkloadPresetsWithHints()
	if err != nil {
		t.Fatal(err)
	}
	for _, preset := range presets {
		for _, a := range preset.RpsHint {
			for _, b := range preset.RpsHint {
				if bandwidth[a.GpuClass] < bandwidth[b.GpuClass] && a.StartRps > b.StartRps+hintRateStep {
					t.Errorf("%s: %s (%.0f GB/s) starts at %v, above %s (%.0f GB/s) at %v", preset.Name,
						a.GpuClass, bandwidth[a.GpuClass], a.StartRps, b.GpuClass, bandwidth[b.GpuClass], b.StartRps)
				}
			}
		}
	}
}

func TestEveryPresetGetsARateForEveryClass(t *testing.T) {
	catalog, err := LoadGpuCatalog()
	if err != nil {
		t.Fatal(err)
	}
	presets, err := WorkloadPresetsWithHints()
	if err != nil {
		t.Fatal(err)
	}
	for _, preset := range presets {
		rates := map[string]RpsHint{}
		for _, hint := range preset.RpsHint {
			if _, twice := rates[hint.GpuClass]; twice {
				t.Errorf("%s: %s has two rates", preset.Name, hint.GpuClass)
			}
			rates[hint.GpuClass] = hint
		}
		for _, gpu := range catalog.Gpus {
			if _, ok := rates[gpu.Id]; !ok {
				t.Errorf("%s: no rate for %s", preset.Name, gpu.Id)
			}
		}
	}
}

func TestARateIsScaledByMemoryBandwidthUnlessThePresetGivesIt(t *testing.T) {
	presets, err := WorkloadPresetsWithHints()
	if err != nil {
		t.Fatal(err)
	}
	var chat WorkloadPreset
	for _, preset := range presets {
		if preset.Name == "chat-short" {
			chat = preset
		}
	}
	rate := func(class string) RpsHint {
		for _, hint := range chat.RpsHint {
			if hint.GpuClass == class {
				return hint
			}
		}
		t.Fatalf("chat-short has no rate for %s", class)
		return RpsHint{}
	}
	// Below the slowest class given (the RTX 3070's 8 RPS at 448 GB/s): proportional, 5.36 → 5.25.
	if l4 := rate("l4-24gb"); l4.StartRps != 5.25 || l4.ScaledFrom == nil || *l4.ScaledFrom != "rtx-3070-8gb" {
		t.Errorf("l4: %+v", l4)
	}
	// Between the 3070 and the A100 80GB (10 RPS at 2,039 GB/s), on a log scale: an RTX 5080 at
	// 960 GB/s gets 8 × 1.25^(ln(960/448)/ln(2039/448)) = 8.91 → 9.
	if rtx := rate("rtx-5080-16gb"); rtx.StartRps != 9 || *rtx.ScaledFrom != "rtx-3070-8gb and a100-80gb" {
		t.Errorf("rtx-5080: %+v", rtx)
	}
	// Above the fastest given (the H100's 20 RPS at 3,350 GB/s): proportional, an H200 28.66 → 28.75.
	if h200 := rate("h200-141gb"); h200.StartRps != 28.75 || *h200.ScaledFrom != "h100-80gb" {
		t.Errorf("h200: %+v", h200)
	}
	// The preset's own H100 rate stands, unmarked.
	if h100 := rate("h100-80gb"); h100.StartRps != 20 || h100.ScaledFrom != nil {
		t.Errorf("h100: %+v", h100)
	}
	// The plain loader is unchanged: runs read the preset as written.
	plain, err := LookupWorkloadPreset("chat-short", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.RpsHint) != 3 {
		t.Errorf("the plain preset has %d hints, want its own 3", len(plain.RpsHint))
	}
}

func TestRateAtEdges(t *testing.T) {
	bandwidth := map[string]float64{"slow": 100, "fast": 400, "twin": 400}
	one := []RpsHint{{GpuClass: "slow", StartRps: 2}}
	// A single given class: proportional on both sides.
	if rate, from := rateAt(one, bandwidth, 50); rate != 1 || from != "slow" {
		t.Errorf("below one: %v from %s", rate, from)
	}
	if rate, _ := rateAt(one, bandwidth, 300); rate != 6 {
		t.Errorf("above one: %v", rate)
	}
	// Two given classes: halfway on a log scale (200 between 100 and 400) is the geometric mean.
	two := []RpsHint{{GpuClass: "slow", StartRps: 2}, {GpuClass: "fast", StartRps: 8}}
	if rate, from := rateAt(two, bandwidth, 200); math.Abs(rate-4) > 1e-9 || from != "slow and fast" {
		t.Errorf("between: %v from %s", rate, from)
	}
	// Exactly at a given class's bandwidth: that class's rate.
	if rate, _ := rateAt(two, bandwidth, 400); rate != 8 {
		t.Errorf("at the fastest: %v", rate)
	}
	// Two given classes with the same bandwidth: no division by zero, a rate from the fastest.
	tied := []RpsHint{{GpuClass: "fast", StartRps: 8}, {GpuClass: "twin", StartRps: 10}}
	if rate, _ := rateAt(tied, bandwidth, 800); math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		t.Errorf("tied: %v", rate)
	}
}
