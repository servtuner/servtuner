package modelsize

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

// tensor is one entry of a test safetensors header.
type tensor struct {
	dtype string
	shape []int64
	bytes int64
}

// safetensorsFile builds a file: its header, then the tensors' bytes (zeros).
func safetensorsFile(t *testing.T, tensors map[string]tensor) []byte {
	t.Helper()
	header := map[string]any{"__metadata__": map[string]string{"format": "pt"}}
	var offset int64
	for name, entry := range tensors {
		header[name] = map[string]any{"dtype": entry.dtype, "shape": entry.shape, "data_offsets": []int64{offset, offset + entry.bytes}}
		offset += entry.bytes
	}
	encoded, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	_ = binary.Write(&file, binary.LittleEndian, uint64(len(encoded)))
	file.Write(encoded)
	file.Write(make([]byte, offset))
	return file.Bytes()
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// repository serves files at /<model>/resolve/<revision>/<file>, as Hugging
// Face and its mirrors do, and records what each request sent.
type repository struct {
	files       map[string][]byte
	token       string // when set, every request needs it
	authorized  []string
	redirectTo  string // when set, file requests redirect there (a CDN)
	servedPaths []string
}

func (r *repository) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	r.servedPaths = append(r.servedPaths, request.URL.Path)
	r.authorized = append(r.authorized, request.Header.Get("Authorization"))
	if r.token != "" && request.Header.Get("Authorization") != "Bearer "+r.token {
		http.Error(writer, "gated", http.StatusUnauthorized)
		return
	}
	name := request.URL.Path[strings.LastIndex(request.URL.Path, "/")+1:]
	if r.redirectTo != "" && !strings.HasPrefix(request.URL.Path, "/cdn/") {
		http.Redirect(writer, request, r.redirectTo+"/cdn/"+name, http.StatusFound)
		return
	}
	body, ok := r.files[name]
	if !ok {
		http.NotFound(writer, request)
		return
	}
	_, _ = writer.Write(body)
}

func shardedQwen(t *testing.T) map[string][]byte {
	t.Helper()
	index, _ := json.Marshal(map[string]any{
		"metadata":   map[string]int64{"total_size": 3000},
		"weight_map": map[string]string{"a": "model-00001-of-00002.safetensors", "b": "model-00002-of-00002.safetensors", "c": "model-00002-of-00002.safetensors"},
	})
	return map[string][]byte{
		"config.json": fixture(t, "qwen3-8b.json"),
		IndexFile:     index,
		"model-00001-of-00002.safetensors": safetensorsFile(t, map[string]tensor{
			"a": {dtype: "BF16", shape: []int64{10, 50}, bytes: 1000},
		}),
		"model-00002-of-00002.safetensors": safetensorsFile(t, map[string]tensor{
			"b": {dtype: "BF16", shape: []int64{500, 2}, bytes: 2000 - 8},
			"c": {dtype: "F32", shape: []int64{2}, bytes: 8},
		}),
	}
}

func mirror(endpoint string, useTLS bool) spec.ModelSizeSource {
	return spec.ModelSizeSource{Kind: spec.ModelSizeSourceKindMirror, Endpoint: &endpoint, Tls: &useTLS}
}

func noSecrets(string, string) (string, error) { return "", errors.New("no secrets in this test") }

func readFrom(t *testing.T, request spec.ModelSizeRequest, options Options) spec.ModelSizeResult {
	t.Helper()
	if options.ReadSecret == nil {
		options.ReadSecret = noSecrets
	}
	result, err := Read(context.Background(), request, options)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	encoded, _ := json.Marshal(result)
	if err := spec.Validate(spec.SchemaModelSizeResult, encoded); err != nil {
		t.Fatalf("the result breaks its schema: %v\n%s", err, encoded)
	}
	return result
}

func TestReadsAShardedModelFromAPlainMirror(t *testing.T) {
	repo := &repository{files: shardedQwen(t)}
	server := tlstest.NewPlainServer(t, repo)
	result := readFrom(t, spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: mirror(server.URL, false)}, Options{})
	if !result.Readable {
		t.Fatalf("not readable: %s", *result.Reason)
	}
	if *result.WeightsBytes != 3000 || *result.Parameters != 1502 {
		t.Errorf("weights %d bytes, %d parameters; want 3000 and 1502", *result.WeightsBytes, *result.Parameters)
	}
	if result.ParametersByDtype["BF16"] != 1500 || result.ParametersByDtype["F32"] != 2 {
		t.Errorf("by dtype %v", result.ParametersByDtype)
	}
	if len(result.WeightFiles) != 2 {
		t.Errorf("weight files %v: each shard once", result.WeightFiles)
	}
	// Qwen3-8B: 36 layers, 8 KV heads of 128, bf16: 2 x 36 x 8 x 128 x 2 bytes.
	kv := result.KvCache
	if kv == nil || kv.BytesPerToken != 147456 || kv.IsUpperBound || *result.MaxContext != 40960 {
		t.Errorf("kv cache %+v, max context %v", kv, result.MaxContext)
	}
	if *result.Architecture != "Qwen3ForCausalLM" || *result.Dtype != "bfloat16" {
		t.Errorf("architecture %s, dtype %s", *result.Architecture, *result.Dtype)
	}
	if !strings.HasPrefix(repo.servedPaths[0], "/Qwen/Qwen3-8B/resolve/main/") {
		t.Errorf("first path %s", repo.servedPaths[0])
	}
}

func TestReadsASingleFileModelWithoutAnIndex(t *testing.T) {
	repo := &repository{files: map[string][]byte{
		"config.json": fixture(t, "qwen3-8b.json"),
		SingleFile:    safetensorsFile(t, map[string]tensor{"w": {dtype: "F16", shape: []int64{4, 4}, bytes: 32}}),
	}}
	server := tlstest.NewPlainServer(t, repo)
	result := readFrom(t, spec.ModelSizeRequest{Model: "org/small", Source: mirror(server.URL, false)}, Options{})
	if !result.Readable || *result.WeightsBytes != 32 || result.WeightFiles[0] != SingleFile {
		t.Fatalf("result %+v", result)
	}
}

func TestATLSMirrorIsVerified(t *testing.T) {
	authority := tlstest.NewAuthority(t)
	server := tlstest.NewTLSServer(t, authority, &repository{files: shardedQwen(t)})
	caFile := tlstest.WriteFile(t, t.TempDir(), "ca.crt", authority.CertPEM)
	request := spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: mirror(server.URL, true)}
	if result := readFrom(t, request, Options{CAFile: caFile}); !result.Readable {
		t.Fatalf("trusted mirror not readable: %s", *result.Reason)
	}
	// Without its CA the mirror is untrusted: refused, and said so.
	untrusted := readFrom(t, request, Options{})
	if untrusted.Readable || !strings.Contains(*untrusted.Reason, "certificate") {
		t.Fatalf("an untrusted mirror was read: %+v", untrusted)
	}
}

func TestTLSMustMatchTheEndpoint(t *testing.T) {
	_, err := Read(context.Background(), spec.ModelSizeRequest{Model: "org/m", Source: mirror("https://mirror.example", false)}, Options{ReadSecret: noSecrets})
	if err == nil {
		t.Fatal("tls false with an https:// endpoint was accepted")
	}
}

func TestAGatedModelNeedsItsToken(t *testing.T) {
	repo := &repository{files: shardedQwen(t), token: "hf_secret"}
	server := tlstest.NewPlainServer(t, repo)
	request := spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: mirror(server.URL, false)}
	withoutToken := readFrom(t, request, Options{})
	if withoutToken.Readable || !strings.Contains(*withoutToken.Reason, "no such model, or it is gated or private") {
		t.Fatalf("without a token: %+v", withoutToken)
	}
	key := "hf"
	request.HfToken = &spec.ModelSizeSecretKey{Secret: "hf-token", Key: &key}
	readSecret := func(name, key string) (string, error) {
		if name != "hf-token" || key != "hf" {
			t.Errorf("read secret %s/%s", name, key)
		}
		return "hf_secret", nil
	}
	if result := readFrom(t, request, Options{ReadSecret: readSecret}); !result.Readable {
		t.Fatalf("with the token: %s", *result.Reason)
	}
	wrong := readFrom(t, request, Options{ReadSecret: func(string, string) (string, error) { return "hf_wrong", nil }})
	if wrong.Readable || !strings.Contains(*wrong.Reason, "credentials given") {
		t.Fatalf("with a wrong token: %+v", wrong)
	}
}

func TestTheTokenStaysOnTheMirrorAcrossARedirect(t *testing.T) {
	cdn := &repository{files: shardedQwen(t)}
	cdnServer := tlstest.NewPlainServer(t, cdn)
	repo := &repository{redirectTo: cdnServer.URL}
	server := tlstest.NewPlainServer(t, repo)
	request := spec.ModelSizeRequest{
		Model: "Qwen/Qwen3-8B", Source: mirror(server.URL, false),
		HfToken: &spec.ModelSizeSecretKey{Secret: "hf-token"},
	}
	result := readFrom(t, request, Options{ReadSecret: func(string, string) (string, error) { return "hf_secret", nil }})
	if !result.Readable {
		t.Fatalf("not readable through the redirect: %s", *result.Reason)
	}
	for _, sent := range repo.authorized {
		if sent != "Bearer hf_secret" {
			t.Errorf("the mirror got %q", sent)
		}
	}
	// httptest servers share 127.0.0.1, so Go keeps the header across ports; on a different host
	// it drops it. What is checked here is that the redirect is followed at all.
	if len(cdn.servedPaths) == 0 {
		t.Error("the redirect was not followed")
	}
}

func TestUnreadableSourcesSayWhy(t *testing.T) {
	empty := tlstest.NewPlainServer(t, &repository{files: map[string][]byte{}})
	noWeights := tlstest.NewPlainServer(t, &repository{files: map[string][]byte{"config.json": fixture(t, "qwen3-8b.json")}})
	claim, gs := "qwen-weights", "gs://models/qwen"
	cases := map[string]struct {
		request spec.ModelSizeRequest
		reason  string
	}{
		"claim": {
			spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: spec.ModelSizeSource{Kind: spec.ModelSizeSourceKindPvc, Claim: &claim}},
			"only the server's pod mounts",
		},
		"gs": {
			spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: spec.ModelSizeSource{Kind: spec.ModelSizeSourceKindObjectStore, Uri: &gs}},
			"not readable yet",
		},
		"no config": {spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: mirror(empty.URL, false)}, "has no config.json"},
		"no safetensors": {
			spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: mirror(noWeights.URL, false)},
			"has no safetensors weights",
		},
		"not a model ID": {spec.ModelSizeRequest{Model: "../etc", Source: mirror(empty.URL, false)}, "not a Hugging Face model ID"},
		"unreachable":    {spec.ModelSizeRequest{Model: "org/m", Source: mirror("http://127.0.0.1:1", false)}, "could not be read"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			result := readFrom(t, testCase.request, Options{})
			if result.Readable || !strings.Contains(*result.Reason, testCase.reason) {
				t.Fatalf("result %+v, want a reason with %q", result, testCase.reason)
			}
		})
	}
}

func TestKVCacheFromRealConfigs(t *testing.T) {
	cases := map[string]struct {
		attention     spec.ModelSizeKvCacheAttention
		bytesPerToken int
		isUpperBound  bool
	}{
		// 27 layers x (kv_lora_rank 512 + qk_rope_head_dim 64) x 2 bytes.
		"deepseek-v2-lite.json": {spec.ModelSizeKvCacheAttentionLatent, 31104, false},
		// 28 layers x 4 KV heads x 128 x 2 (key and value) x 2 bytes (float16).
		"qwen2.5-7b-gptq.json": {spec.ModelSizeKvCacheAttentionStandard, 57344, false},
		// Gemma 3 interleaves 512-token sliding windows: full attention is an upper bound.
		"gemma-3-1b.json": {spec.ModelSizeKvCacheAttentionStandard, 26 * 1 * 256 * 2 * 2, true},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			config, err := parseConfig(fixture(t, name))
			if err != nil {
				t.Fatal(err)
			}
			kv, reason := config.kvCache()
			if kv == nil {
				t.Fatalf("no kv cache: %s", reason)
			}
			if kv.Attention != want.attention || kv.BytesPerToken != want.bytesPerToken || kv.IsUpperBound != want.isUpperBound {
				t.Errorf("kv cache %+v, want %+v", *kv, want)
			}
		})
	}
	// LLaVA's text_config leaves the layer count to the Llama defaults: said, not guessed.
	config, err := parseConfig(fixture(t, "llava-1.5-7b.json"))
	if err != nil {
		t.Fatal(err)
	}
	if kv, reason := config.kvCache(); kv != nil || !strings.Contains(reason, "num_hidden_layers") {
		t.Errorf("llava: kv %+v, reason %q", kv, reason)
	}
	gptq, _ := parseConfig(fixture(t, "qwen2.5-7b-gptq.json"))
	if gptq.QuantizationConfig == nil || gptq.QuantizationConfig.QuantMethod != "gptq" {
		t.Errorf("gptq quantization %+v", gptq.QuantizationConfig)
	}
}

func TestABrokenHeaderIsNotRead(t *testing.T) {
	for name, body := range map[string][]byte{
		"short":     {1, 2, 3},
		"too large": binary.LittleEndian.AppendUint64(nil, maxHeaderBytes+1),
		"not json":  append(binary.LittleEndian.AppendUint64(nil, 3), []byte("abc")...),
	} {
		if _, err := readHeader(bytes.NewReader(body)); err == nil {
			t.Errorf("%s: a broken header was read", name)
		}
	}
}

// A model that ties its output head to the embeddings may still store lm_head.weight beside the
// embeddings; the server loads one matrix, so the weights count it once (Qwen3-0.6B: 1.40 GiB on
// disk, 1.12 GiB loaded). The files' size on disk keeps both.
func TestATiedOutputHeadIsCountedOnce(t *testing.T) {
	config := func(tie string) []byte {
		return []byte(strings.Replace(string(fixture(t, "qwen3-8b.json")), `"tie_word_embeddings": false`, tie, 1))
	}
	embedding := tensor{dtype: "BF16", shape: []int64{100, 4}, bytes: 800}
	layer := tensor{dtype: "BF16", shape: []int64{10, 10}, bytes: 200}
	read := func(t *testing.T, files map[string][]byte) spec.ModelSizeResult {
		t.Helper()
		server := tlstest.NewPlainServer(t, &repository{files: files})
		return readFrom(t, spec.ModelSizeRequest{Model: "org/tied", Source: mirror(server.URL, false)}, Options{})
	}
	single := func(tie string, tensors map[string]tensor) map[string][]byte {
		return map[string][]byte{"config.json": config(tie), SingleFile: safetensorsFile(t, tensors)}
	}
	twin := map[string]tensor{"model.embed_tokens.weight": embedding, "lm_head.weight": embedding, "model.layers.0.w": layer}
	cases := map[string]struct {
		files map[string][]byte
		want  int
	}{
		"tied, with its embedding twin": {single(`"tie_word_embeddings": true`, twin), 1000},
		"untied":                        {single(`"tie_word_embeddings": false`, twin), 1800},
		// Absent usually means the class default, untied for most language models: both are real.
		"absent": {single(`"unrelated": false`, twin), 1800},
		"tied, a nested head name": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "language_model.lm_head.weight": embedding, "model.layers.0.w": layer,
		}), 1000},
		// A head in another dtype than the embeddings is not taken for a copy: counted (errs high).
		"tied, a head of another dtype": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "lm_head.weight": {dtype: "F32", shape: []int64{100, 4}, bytes: 1600}, "model.layers.0.w": layer,
		}), 2600},
		// Only the language model's head can go: with no twin it stays, and so does the talker's.
		"tied, the language model's head has no twin": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "lm_head.weight": {dtype: "F32", shape: []int64{100, 4}, bytes: 1600},
			"talker.lm_head.weight": embedding, "model.layers.0.w": layer,
		}), 3400},
		// A talker's embedding is its own module's, not the language model head's twin.
		"tied, only a talker's embedding matches": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"lm_head.weight": embedding, "talker.lm_head.weight": {dtype: "BF16", shape: []int64{50, 4}, bytes: 400},
			"talker.model.embed_tokens.weight": embedding, "model.layers.0.w": layer,
		}), 2200},
		// The flag is the language model's: one head goes, a second (a talker's) stays.
		"tied, two heads": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "lm_head.weight": embedding, "talker.lm_head.weight": embedding, "model.layers.0.w": layer,
		}), 1800},
		// A writer that deduplicates shared tensors may keep only the head's name: the only copy stays.
		"tied, head stored alone": {single(`"tie_word_embeddings": true`, map[string]tensor{"lm_head.weight": embedding, "model.layers.0.w": layer}), 1000},
		// Not an output head: no dot before lm_head.
		"a name that only ends the same way": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "audio_lm_head.weight": embedding, "model.layers.0.w": layer,
		}), 1800},
		// A different shape is not a copy of the embeddings.
		"a head of another shape": {single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": embedding, "lm_head.weight": {dtype: "BF16", shape: []int64{100, 2}, bytes: 400}, "model.layers.0.w": layer,
		}), 1400},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			result := read(t, testCase.files)
			if *result.WeightsBytes != testCase.want {
				t.Errorf("weights %d bytes, %v; want %d bytes", *result.WeightsBytes, result.ParametersByDtype, testCase.want)
			}
		})
	}
	t.Run("sharded: head and embedding in different files", func(t *testing.T) {
		index, _ := json.Marshal(map[string]any{"weight_map": map[string]string{
			"model.embed_tokens.weight": "a.safetensors", "lm_head.weight": "b.safetensors", "model.layers.0.w": "b.safetensors",
		}})
		files := map[string][]byte{
			"config.json":   config(`"tie_word_embeddings": true`),
			IndexFile:       index,
			"a.safetensors": safetensorsFile(t, map[string]tensor{"model.embed_tokens.weight": embedding}),
			"b.safetensors": safetensorsFile(t, map[string]tensor{"lm_head.weight": embedding, "model.layers.0.w": layer}),
		}
		result := read(t, files)
		if *result.WeightsBytes != 1000 {
			t.Errorf("weights %d bytes, want 1000", *result.WeightsBytes)
		}
		// On disk both copies stay: each file is its 8-byte length, its header and its data.
		want := len(files["a.safetensors"]) + len(files["b.safetensors"])
		if *result.FileBytes != want {
			t.Errorf("file bytes %d, want %d", *result.FileBytes, want)
		}
	})
	nested := func(t *testing.T, outer map[string]any, key string, inner map[string]any) []byte {
		t.Helper()
		text := map[string]any{}
		_ = json.Unmarshal(fixture(t, "qwen3-8b.json"), &text)
		delete(text, "tie_word_embeddings")
		maps.Copy(text, inner)
		document := map[string]any{"architectures": []string{"Vision"}}
		maps.Copy(document, outer)
		if key == "thinker_config" {
			document[key] = map[string]any{"text_config": text}
		} else {
			document[key] = text
		}
		encoded, _ := json.Marshal(document)
		return encoded
	}
	for name, testCase := range map[string]struct {
		config []byte
		want   int
	}{
		"text_config unties, outer ties":    {nested(t, map[string]any{"tie_word_embeddings": true}, "text_config", map[string]any{"tie_word_embeddings": false}), 1800},
		"outer ties, text_config says none": {nested(t, map[string]any{"tie_word_embeddings": true}, "text_config", nil), 1000},
		// Pixtral, Qwen2-Audio: no flag anywhere, a Mistral or Qwen2 language model, untied.
		"no flag outside or in text_config": {nested(t, nil, "text_config", nil), 1800},
		"llm_config ties (InternVL)":        {nested(t, nil, "llm_config", map[string]any{"tie_word_embeddings": true}), 1000},
		"llm_config unties":                 {nested(t, nil, "llm_config", map[string]any{"tie_word_embeddings": false}), 1800},
		"thinker_config.text_config ties":   {nested(t, nil, "thinker_config", map[string]any{"tie_word_embeddings": true}), 1000},
	} {
		t.Run("multimodal: "+name, func(t *testing.T) {
			result := read(t, map[string][]byte{"config.json": testCase.config, SingleFile: safetensorsFile(t, twin)})
			if *result.WeightsBytes != testCase.want {
				t.Errorf("weights %d bytes, want %d", *result.WeightsBytes, testCase.want)
			}
			if *result.Architecture != "Vision" || result.KvCache == nil || result.KvCache.BytesPerToken != 147456 {
				t.Errorf("the nested language model was not read: %s, %+v", *result.Architecture, result.KvCache)
			}
		})
	}
	t.Run("a top-level language model with the tie stated in text_config", func(t *testing.T) {
		document := map[string]any{}
		_ = json.Unmarshal(config(`"unrelated": false`), &document)
		document["text_config"] = map[string]any{"tie_word_embeddings": true}
		encoded, _ := json.Marshal(document)
		if result := read(t, map[string][]byte{"config.json": encoded, SingleFile: safetensorsFile(t, twin)}); *result.WeightsBytes != 1000 {
			t.Errorf("weights %d bytes, want 1000", *result.WeightsBytes)
		}
	})
	t.Run("text_config null beside a real llm_config", func(t *testing.T) {
		encoded := nested(t, nil, "llm_config", map[string]any{"tie_word_embeddings": true})
		document := map[string]any{}
		_ = json.Unmarshal(encoded, &document)
		document["text_config"] = nil
		encoded, _ = json.Marshal(document)
		result := read(t, map[string][]byte{"config.json": encoded, SingleFile: safetensorsFile(t, twin)})
		if *result.WeightsBytes != 1000 || result.KvCache == nil {
			t.Errorf("weights %d bytes, kv %+v: llm_config was not read", *result.WeightsBytes, result.KvCache)
		}
	})
	t.Run("a head that was its dtype's only tensor leaves no empty dtype", func(t *testing.T) {
		result := read(t, single(`"tie_word_embeddings": true`, map[string]tensor{
			"model.embed_tokens.weight": {dtype: "F16", shape: []int64{100, 4}, bytes: 800},
			"lm_head.weight":            {dtype: "F16", shape: []int64{100, 4}, bytes: 800},
			"model.layers.0.w":          layer,
		}))
		if result.ParametersByDtype["F16"] != 400 || result.ParametersByDtype["BF16"] != 100 || *result.WeightsBytes != 1000 {
			t.Errorf("by dtype %v, weights %d", result.ParametersByDtype, *result.WeightsBytes)
		}
	})
	t.Run("file bytes of a single file", func(t *testing.T) {
		files := single(`"tie_word_embeddings": true`, twin)
		if result := read(t, files); *result.FileBytes != len(files[SingleFile]) {
			t.Errorf("file bytes %d, want %d", *result.FileBytes, len(files[SingleFile]))
		}
	})
}
