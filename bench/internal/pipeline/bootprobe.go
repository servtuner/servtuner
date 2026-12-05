package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
	"github.com/servtuner/servtuner/bench/internal/tlsconfig"
)

// errNoCacheConfig: the target serves no vllm:cache_config_info, so its KV
// capacity is unknown. A probe must not guess it.
var errNoCacheConfig = errors.New("the target's /metrics has no vllm:cache_config_info with num_gpu_blocks and block_size")

// BootProbe reads the KV capacity of a vLLM that booted with no load:
// num_gpu_blocks and block_size from
// vllm:cache_config_info on its /metrics, fetched through the target's own
// hop and credentials as a run would, and
// c_kv = num_gpu_blocks x block_size / tokens per request. Only a booted target gets here: one that did not boot is the
// deployer's infeasible result, not a probe.
func BootProbe(ctx context.Context, secretsDir string, request spec.BootProbeRequest) (spec.TuningBootResult, error) {
	if request.Target.Type != spec.TargetTypeVllm && request.Target.Type != spec.TargetTypeSglang {
		return spec.TuningBootResult{}, fmt.Errorf("target.type %s: a boot probe reads vLLM's or SGLang's KV capacity", request.Target.Type)
	}
	if secretsDir == "" {
		secretsDir = DefaultSecretsDir
	}
	stored := secrets{dir: secretsDir}
	hop, err := stored.hop("target", request.Target.Tls, request.Target.Endpoint)
	if err != nil {
		return spec.TuningBootResult{}, err
	}
	token, err := stored.bearerToken(request.Target.Auth)
	if err != nil {
		return spec.TuningBootResult{}, err
	}
	client, err := tlsconfig.NewHTTPClient(hop, checkRequestTimeout)
	if err != nil {
		return spec.TuningBootResult{}, err
	}
	adapter, err := target.AdapterFor(request.Target.Type)
	if err != nil {
		return spec.TuningBootResult{}, err
	}
	endpoint := target.Endpoint{Client: client, BaseURL: request.Target.Endpoint}
	if token != "" {
		endpoint.Authorization = "Bearer " + token
	}
	// Only the cache config matters here: a failing /version or /v1/models
	// does not make the KV capacity unknown, so their errors count only when
	// the cache config is missing too.
	info, infoErr := adapter.Info(ctx, endpoint)
	tokens, blocks, err := kvCapacity(request.Target.Type, info)
	if err != nil {
		return spec.TuningBootResult{}, errors.Join(err, infoErr)
	}
	cKV := float64(tokens) / request.TokensPerRequest
	result := spec.TuningBootResult{
		Knobs: request.Knobs, Outcome: spec.TuningBootOutcomeFeasible, NumGpuBlocks: &blocks, CKv: &cKV,
	}
	if request.Target.Type == spec.TargetTypeVllm {
		result.MemoryTierTokens = memoryTierTokens(ctx, stored, request.Target)
		// The version that measured this capacity: reusing the boot later needs the same one.
		result.VllmVersion = info.TargetInfo.Version
	}
	return result, nil
}

// memoryTierTokens is the tokens the target's KV offload memory tier holds
// before it evicts, read from its frontend through its own hop and key, or nil
// without one. The memory tier is not the GPU's capacity, so a frontend that
// cannot be read leaves the figure out rather than failing the probe.
func memoryTierTokens(ctx context.Context, stored secrets, runTarget spec.Target) *float64 {
	offload := runTarget.KvOffload
	if offload == nil {
		return nil
	}
	hop, err := stored.hop("target.kv_offload", offload.Tls, offload.Endpoint)
	if err != nil {
		return nil
	}
	client, err := tlsconfig.NewHTTPClient(hop, checkRequestTimeout)
	if err != nil {
		return nil
	}
	authorization, err := stored.kvOffloadAuthorization(offload)
	if err != nil {
		return nil
	}
	// A partial read is no figure: without /config the watermark would be LMCache's default, not
	// the deployed one (a knob), and the figure would look measured.
	server, err := target.FetchKVOffloadServer(ctx, target.Endpoint{Client: client, BaseURL: offload.Endpoint, Authorization: authorization})
	if err != nil {
		return nil
	}
	// Nor is a config without the watermark: LMCache's default would stand in for the deployed one.
	if _, reported := server.Config[analyze.LMCacheWatermarkKey].(float64); !reported {
		return nil
	}
	tokens, ok := analyze.MemoryTierTokens(server, runTarget.Model)
	if !ok {
		return nil
	}
	return &tokens
}

// wholeNumber parses a cache_config_info label that holds an integer; vLLM
// leaves num_gpu_blocks as "None" until the KV cache is allocated.
func wholeNumber(text string) (int, bool) {
	value, err := strconv.Atoi(text)
	return value, err == nil && value >= 0
}

// errNoKVPool: SGLang's /server_info gave no max_total_num_tokens, so its KV
// capacity is unknown.
var errNoKVPool = errors.New("the target's /server_info has no max_total_num_tokens")

// kvCapacity is a booted server's KV cache in tokens, and in the blocks propose
// folds boots of equal capacity by: vLLM's num_gpu_blocks x block_size from
// vllm:cache_config_info, or SGLang's max_total_num_tokens, its pool in pages
// (tokens / page_size) as the blocks.
func kvCapacity(targetType spec.TargetType, info target.Info) (tokens, blocks int, err error) {
	config := info.TargetInfo.CacheConfig
	if targetType == spec.TargetTypeSglang {
		tokens, ok := wholeNumber(config[target.SGLangMaxTotalNumTokens])
		if !ok {
			return 0, 0, errNoKVPool
		}
		pageSize, ok := wholeNumber(config[target.SGLangPageSize])
		if !ok || pageSize == 0 {
			pageSize = 1 // SGLang's default page size
		}
		return tokens, tokens / pageSize, nil
	}
	blocks, blockOK := wholeNumber(config["num_gpu_blocks"])
	blockSize, sizeOK := wholeNumber(config["block_size"])
	if !blockOK || !sizeOK {
		return 0, 0, errNoCacheConfig
	}
	return blocks * blockSize, blocks, nil
}
