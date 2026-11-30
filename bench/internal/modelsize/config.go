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
	LlmConfig             json.RawMessage `json:"llm_config"`
	ThinkerConfig         json.RawMessage `json:"thinker_config"`
}

type quantization struct {
	QuantMethod string `json:"quant_method"`
}

// parseConfig reads config.json. A multimodal model nests its language model's fields: under
// text_config (LLaVA, Pixtral, Qwen2-Audio), llm_config (InternVL) or thinker_config.text_config
// (Qwen2.5-Omni); the nested one fills the fields the top level lacks.
func parseConfig(body []byte) (modelConfig, error) {
	var config modelConfig
	if err := json.Unmarshal(body, &config); err != nil {
		return modelConfig{}, fmt.Errorf("config.json is not JSON: %w", err)
	}
	nested, where, err := languageModelConfig(config)
	if err != nil {
		return modelConfig{}, err
	}
	if config.NumHiddenLayers > 0 || nested == nil {
		// The top level is the language model; a nested one may still state the head's tie.
		if nested != nil && config.TieWordEmbeddings == nil {
			var text struct {
				TieWordEmbeddings *bool `json:"tie_word_embeddings"`
			}
			if json.Unmarshal(nested, &text) == nil {
				config.TieWordEmbeddings = text.TieWordEmbeddings
			}
		}
		return config, nil
	}
	var text modelConfig
	if err := json.Unmarshal(nested, &text); err != nil {
		return modelConfig{}, fmt.Errorf("config.json's %s is not an object: %w", where, err)
	}
	text.Architectures = config.Architectures
	text.QuantizationConfig = firstNonNil(config.QuantizationConfig, text.QuantizationConfig)
	// The language model's own setting governs its head; the outer one only when it has none.
	text.TieWordEmbeddings = firstNonNil(text.TieWordEmbeddings, config.TieWordEmbeddings)
	if text.TorchDtype == "" && text.Dtype == "" {
		text.TorchDtype, text.Dtype = config.TorchDtype, config.Dtype
	}
	return text, nil
}

// languageModelConfig is the nested language model config, and where it was found.
func languageModelConfig(config modelConfig) (json.RawMessage, string, error) {
	if present(config.TextConfig) {
		return config.TextConfig, "text_config", nil
	}
	if present(config.LlmConfig) {
		return config.LlmConfig, "llm_config", nil
	}
	if present(config.ThinkerConfig) {
		var thinker struct {
			TextConfig json.RawMessage `json:"text_config"`
		}
		if err := json.Unmarshal(config.ThinkerConfig, &thinker); err != nil {
			return nil, "", fmt.Errorf("config.json's thinker_config is not an object: %w", err)
		}
		if present(thinker.TextConfig) {
			return thinker.TextConfig, "thinker_config.text_config", nil
		}
	}
	return nil, "", nil
}

// present says whether a nested config is there: "text_config": null is not.
func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func firstNonNil[T any](values ...*T) *T {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// tiesEmbeddings says whether the config states that the output head shares the input
// embeddings' weights. Only an explicit true counts: transformers writes a config as a diff
// against its model class's defaults, and most language models (Llama, Mistral, Qwen2) default
// to untied, so an absent flag usually means two real matrices. Leaving a real head out would
// understate the weights by a whole matrix (pixtral-12b: 1.3 GB); keeping a tied one whose class
// defaults to tied (rare: such models usually store only the embeddings) overstates by one.
func (c modelConfig) tiesEmbeddings() bool {
	return c.TieWordEmbeddings != nil && *c.TieWordEmbeddings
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
