package modelsize

import (
	"encoding/json"
	"fmt"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// kvPerElement is the number of cache tensors per layer and head: a key and a value.
const kvPerElement = 2

// dtypeBytes is the size of one element of each torch_dtype config.json names,
// which is also what the server keeps the KV cache in by default.
var dtypeBytes = map[string]int{
	"float32": 4, "float": 4,
	"bfloat16": 2, "float16": 2, "half": 2,
	"float8_e4m3fn": 1, "float8_e5m2": 1,
}

// modelConfig is the part of config.json the estimate reads. Multimodal models
// nest the language model's fields under text_config.
type modelConfig struct {
	Architectures         []string        `json:"architectures"`
	TorchDtype            string          `json:"torch_dtype"`
	Dtype                 string          `json:"dtype"`
	MaxPositionEmbeddings int             `json:"max_position_embeddings"`
	NumHiddenLayers       int             `json:"num_hidden_layers"`
	NumAttentionHeads     int             `json:"num_attention_heads"`
	NumKeyValueHeads      int             `json:"num_key_value_heads"`
	HiddenSize            int             `json:"hidden_size"`
	HeadDim               int             `json:"head_dim"`
	KvLoraRank            int             `json:"kv_lora_rank"`
	QkRopeHeadDim         int             `json:"qk_rope_head_dim"`
	SlidingWindow         *int            `json:"sliding_window"`
	UseSlidingWindow      *bool           `json:"use_sliding_window"`
	LayerTypes            []string        `json:"layer_types"`
	QuantizationConfig    *quantization   `json:"quantization_config"`
	TieWordEmbeddings     *bool           `json:"tie_word_embeddings"`
	TextConfig            json.RawMessage `json:"text_config"`
}

type quantization struct {
	QuantMethod string `json:"quant_method"`
}

// parseConfig reads config.json, with a multimodal model's text_config
// filling the fields the top level lacks.
func parseConfig(body []byte) (modelConfig, error) {
	var config modelConfig
	if err := json.Unmarshal(body, &config); err != nil {
		return modelConfig{}, fmt.Errorf("config.json is not JSON: %w", err)
	}
	if config.NumHiddenLayers == 0 && len(config.TextConfig) > 0 {
		var text modelConfig
		if err := json.Unmarshal(config.TextConfig, &text); err != nil {
			return modelConfig{}, fmt.Errorf("config.json's text_config is not an object: %w", err)
		}
		text.Architectures = config.Architectures
		text.QuantizationConfig = firstNonNil(config.QuantizationConfig, text.QuantizationConfig)
		// The language model's own setting governs its head; the outer one only when it has none.
		text.TieWordEmbeddings = firstNonNil(text.TieWordEmbeddings, config.TieWordEmbeddings)
		if text.TorchDtype == "" && text.Dtype == "" {
			text.TorchDtype, text.Dtype = config.TorchDtype, config.Dtype
		}
		config = text
	}
	return config, nil
}

func firstNonNil[T any](values ...*T) *T {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// tiesEmbeddings says whether the output head shares the input embeddings' weights. Absent
// means yes: transformers' PretrainedConfig defaults it to true and vLLM reads it from there.
// An architecture whose class defaults it to false writes false into config.json, and a wrong
// "yes" costs little here: a head is only left out when its embedding twin is stored too.
func (c modelConfig) tiesEmbeddings() bool {
	return c.TieWordEmbeddings == nil || *c.TieWordEmbeddings
}

// dtype is the weights' default dtype: torch_dtype, or dtype in newer configs.
func (c modelConfig) dtype() string {
	if c.TorchDtype != "" {
		return c.TorchDtype
	}
	return c.Dtype
}

// kvCache is the KV cache one token takes, or why it cannot be worked out.
func (c modelConfig) kvCache() (*spec.ModelSizeKvCache, string) {
	elementBytes, ok := dtypeBytes[c.dtype()]
	if !ok {
		return nil, fmt.Sprintf("config.json's dtype %q is not one servtuner knows the size of", c.dtype())
	}
	if c.NumHiddenLayers <= 0 {
		return nil, "config.json has no num_hidden_layers"
	}
	// Sliding-window and linear-attention layers keep less than full attention.
	isUpperBound := len(c.LayerTypes) > 0 || (c.SlidingWindow != nil && (c.UseSlidingWindow == nil || *c.UseSlidingWindow))
	if c.KvLoraRank > 0 {
		// Multi-head latent attention caches one compressed latent and the rope key per layer.
		perToken := c.NumHiddenLayers * (c.KvLoraRank + c.QkRopeHeadDim) * elementBytes
		return &spec.ModelSizeKvCache{
			Attention: spec.ModelSizeKvCacheAttentionLatent, Layers: c.NumHiddenLayers,
			BytesPerToken: perToken, IsUpperBound: isUpperBound,
		}, ""
	}
	kvHeads := c.NumKeyValueHeads
	if kvHeads == 0 {
		kvHeads = c.NumAttentionHeads // no grouped-query attention: one KV head per head
	}
	if kvHeads <= 0 {
		return nil, "config.json has neither num_key_value_heads nor num_attention_heads"
	}
	headDim := c.HeadDim
	if headDim == 0 && c.NumAttentionHeads > 0 {
		headDim = c.HiddenSize / c.NumAttentionHeads
	}
	if headDim <= 0 {
		return nil, "config.json has neither head_dim nor hidden_size and num_attention_heads"
	}
	return &spec.ModelSizeKvCache{
		Attention: spec.ModelSizeKvCacheAttentionStandard, Layers: c.NumHiddenLayers,
		KvHeads: &kvHeads, HeadDim: &headDim,
		BytesPerToken: kvPerElement * c.NumHiddenLayers * kvHeads * headDim * elementBytes,
		IsUpperBound:  isUpperBound,
	}, ""
}
