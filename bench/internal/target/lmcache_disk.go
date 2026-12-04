package target

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
)

// A managed LMCache's disk tier: LMCache's fs_native storage adapter, the one local-disk adapter that
// caps what it keeps. Its max_capacity_gb bounds the disk only beside an eviction block; the plain fs
// adapter has no capacity at all and keeps every file it writes.
const (
	lmcacheL2AdapterFlag   = "--l2-adapter"
	lmcacheDiskAdapterType = "fs_native"
	// LRU, evicting a fifth of the tier once it is 80% full: LMCache's defaults for its memory tier
	// (--eviction-trigger-watermark 0.8, --eviction-ratio 0.2), so both tiers evict alike.
	lmcacheDiskEvictionPolicy   = "LRU"
	lmcacheDiskTriggerWatermark = 0.8
	lmcacheDiskEvictionRatio    = 0.2
	// MaxLMCacheDiskTierGB bounds a disk tier as the api bounds a memory tier (MAX_KV_OFFLOAD_GB).
	MaxLMCacheDiskTierGB = 4096
)

type lmcacheDiskAdapter struct {
	Type          string              `json:"type"`
	BasePath      string              `json:"base_path"`
	MaxCapacityGB float64             `json:"max_capacity_gb"`
	Eviction      lmcacheDiskEviction `json:"eviction"`
}

type lmcacheDiskEviction struct {
	Policy           string  `json:"eviction_policy"`
	TriggerWatermark float64 `json:"trigger_watermark"`
	Ratio            float64 `json:"eviction_ratio"`
}

// LMCacheDiskAdapterArg is the `lmcache server` argument that gives it a disk tier of gigabytes (GiB, as
// LMCache counts them) in dir, an absolute path the caller owns: the deployer's emptyDir, or the
// launcher's own directory. A request never names the path, since an adapter writes wherever it is told.
func LMCacheDiskAdapterArg(dir string, gigabytes float64) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("disk tier: %q is not an absolute path", dir)
	}
	if math.IsNaN(gigabytes) || math.IsInf(gigabytes, 0) || gigabytes <= 0 || gigabytes > MaxLMCacheDiskTierGB {
		return "", fmt.Errorf("disk tier: %v GB is not a size above 0 and at most %d", gigabytes, MaxLMCacheDiskTierGB)
	}
	adapter, err := json.Marshal(lmcacheDiskAdapter{
		Type: lmcacheDiskAdapterType, BasePath: filepath.Clean(dir), MaxCapacityGB: gigabytes,
		Eviction: lmcacheDiskEviction{
			Policy: lmcacheDiskEvictionPolicy, TriggerWatermark: lmcacheDiskTriggerWatermark, Ratio: lmcacheDiskEvictionRatio,
		},
	})
	if err != nil {
		return "", err
	}
	return lmcacheL2AdapterFlag + "=" + string(adapter), nil
}
