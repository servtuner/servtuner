package modelsize

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// safetensors files start with an 8-byte little-endian header length, then a
// JSON header naming every tensor's dtype, shape and byte range.
const headerLengthBytes = 8

// maxHeaderBytes is the safetensors format's own cap on the header (100 MB);
// a longer one is not a safetensors file.
const maxHeaderBytes = 100_000_000

// IndexFile and SingleFile are the names Hugging Face repositories use for
// sharded and single-file safetensors weights.
const (
	IndexFile  = "model.safetensors.index.json"
	SingleFile = "model.safetensors"
)

type tensorInfo struct {
	Dtype       string  `json:"dtype"`
	Shape       []int64 `json:"shape"`
	DataOffsets []int64 `json:"data_offsets"`
}

// A tensor's place in the totals, kept for the output heads and the input embeddings so a tied
// head stored next to its embeddings can be left out.
type namedTensor struct {
	name     string
	dtype    string
	shape    []int64
	bytes    int64
	elements int64
}

// tensorTotals is what one or more headers add up to.
type tensorTotals struct {
	bytes      int64
	parameters int64
	byDtype    map[string]int64
	// fileBytes is the files' size on disk, headers included.
	fileBytes  int64
	heads      []namedTensor
	embeddings []namedTensor
}

func (t *tensorTotals) add(other tensorTotals) {
	t.bytes += other.bytes
	t.parameters += other.parameters
	t.fileBytes += other.fileBytes
	if t.byDtype == nil {
		t.byDtype = map[string]int64{}
	}
	for dtype, count := range other.byDtype {
		t.byDtype[dtype] += count
	}
	t.heads = append(t.heads, other.heads...)
	t.embeddings = append(t.embeddings, other.embeddings...)
}

// isOutputHead matches the output layer's weight, at the top or nested ("language_model.lm_head.weight"),
// and nothing that merely ends the same way ("audio_lm_head.weight").
func isOutputHead(name string) bool {
	return name == "lm_head.weight" || strings.HasSuffix(name, ".lm_head.weight")
}

// embeddingNames are the input embedding weights the common architectures store.
var embeddingNames = []string{"embed_tokens.weight", "wte.weight", "word_embeddings.weight"}

func isInputEmbedding(name string) bool {
	for _, embedding := range embeddingNames {
		if name == embedding || strings.HasSuffix(name, "."+embedding) {
			return true
		}
	}
	return false
}

// withoutTiedHead leaves out the language model's output head when it is a second copy of its
// input embedding stored beside it (the same shape and dtype): the server loads one matrix for
// both. The tie flag is the language model's, so only its head can go: the shortest name
// (lm_head.weight before language_model.lm_head.weight, then by name). A head stored alone is
// the only copy of the tied matrix and stays, and so does every other head (a talker's).
// The twin must not belong to another head's module: an embedding under it
// (talker.model.embed_tokens.weight beside talker.lm_head.weight) is that module's. Checkpoints
// name the language model's own pair under different prefixes (lm_head.weight beside
// model.language_model.embed_tokens.weight), so nothing more is asked of the twin's name.
// Left counted, so the figure errs high there: a tied head stored in another dtype than its
// embedding, or beside an embedding named otherwise (shared.weight, tok_embeddings.weight).
func (t tensorTotals) withoutTiedHead() tensorTotals {
	if len(t.heads) == 0 {
		return t
	}
	heads := slices.Clone(t.heads)
	slices.SortFunc(heads, func(a, b namedTensor) int {
		return cmp.Or(cmp.Compare(len(a.name), len(b.name)), cmp.Compare(a.name, b.name))
	})
	head := heads[0]
	var others []string
	for _, other := range heads[1:] {
		if prefix := moduleOf(other.name); prefix != "" && prefix != moduleOf(head.name) {
			others = append(others, prefix)
		}
	}
	twin := slices.ContainsFunc(t.embeddings, func(embedding namedTensor) bool {
		inOtherModule := slices.ContainsFunc(others, func(prefix string) bool { return strings.HasPrefix(embedding.name, prefix) })
		return !inOtherModule && embedding.dtype == head.dtype && slices.Equal(embedding.shape, head.shape)
	})
	if !twin {
		return t
	}
	out := t
	out.byDtype = maps.Clone(t.byDtype)
	out.bytes -= head.bytes
	out.parameters -= head.elements
	out.byDtype[head.dtype] -= head.elements
	if out.byDtype[head.dtype] == 0 {
		delete(out.byDtype, head.dtype) // the head was this dtype's only tensor
	}
	return out
}

// moduleOf is what a head's name starts with before lm_head.weight: "" at the top, "talker." nested.
func moduleOf(headName string) string {
	return strings.TrimSuffix(headName, "lm_head.weight")
}

// readHeader reads one file's header from the start of its stream, and nothing
// after it: the caller closes the stream without reading the tensors.
func readHeader(stream io.Reader) (tensorTotals, error) {
	var lengthBytes [headerLengthBytes]byte
	if _, err := io.ReadFull(stream, lengthBytes[:]); err != nil {
		return tensorTotals{}, fmt.Errorf("read the header length: %w", err)
	}
	length := binary.LittleEndian.Uint64(lengthBytes[:])
	if length == 0 || length > maxHeaderBytes {
		return tensorTotals{}, fmt.Errorf("header length %d is not a safetensors header", length)
	}
	header := make([]byte, length)
	if _, err := io.ReadFull(stream, header); err != nil {
		return tensorTotals{}, fmt.Errorf("read the header: %w", err)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(header, &entries); err != nil {
		return tensorTotals{}, fmt.Errorf("the header is not JSON: %w", err)
	}
	totals := tensorTotals{byDtype: map[string]int64{}}
	var dataEnd int64
	for name, raw := range entries {
		if name == "__metadata__" {
			continue
		}
		var tensor tensorInfo
		if err := json.Unmarshal(raw, &tensor); err != nil || len(tensor.DataOffsets) != 2 {
			return tensorTotals{}, fmt.Errorf("tensor %s has no dtype, shape and data_offsets", name)
		}
		elements := int64(1)
		for _, size := range tensor.Shape {
			elements *= size
		}
		size := tensor.DataOffsets[1] - tensor.DataOffsets[0]
		dataEnd = max(dataEnd, tensor.DataOffsets[1])
		totals.bytes += size
		totals.parameters += elements
		totals.byDtype[tensor.Dtype] += elements
		named := namedTensor{name: name, dtype: tensor.Dtype, shape: tensor.Shape, bytes: size, elements: elements}
		switch {
		case isOutputHead(name):
			totals.heads = append(totals.heads, named)
		case isInputEmbedding(name):
			totals.embeddings = append(totals.embeddings, named)
		}
	}
	totals.fileBytes = headerLengthBytes + int64(length) + dataEnd
	return totals, nil
}

// weightFiles lists the shards an index names, each once, in the order first seen.
func weightFiles(index []byte) ([]string, error) {
	var parsed struct {
		WeightMap map[string]string `json:"weight_map"`
	}
	if err := json.Unmarshal(index, &parsed); err != nil {
		return nil, fmt.Errorf("%s is not JSON: %w", IndexFile, err)
	}
	if len(parsed.WeightMap) == 0 {
		return nil, fmt.Errorf("%s has no weight_map", IndexFile)
	}
	seen := map[string]bool{}
	var files []string
	for _, file := range parsed.WeightMap {
		if !seen[file] {
			seen[file] = true
			files = append(files, file)
		}
	}
	slices.Sort(files)
	return files, nil
}
