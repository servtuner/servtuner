package modelsize

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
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

// outputHeadSuffix names the output layer's weight ("lm_head.weight", or nested in a
// multimodal model). A model that ties it to the input embeddings may still store it, and the
// server then loads only one of the two.
const outputHeadSuffix = "lm_head.weight"

// tensorTotals is what one or more headers add up to, with the output head counted apart so a
// tied one can be left out.
type tensorTotals struct {
	bytes      int64
	parameters int64
	byDtype    map[string]int64
	head       *tensorTotals
}

func (t *tensorTotals) add(other tensorTotals) {
	t.bytes += other.bytes
	t.parameters += other.parameters
	if t.byDtype == nil {
		t.byDtype = map[string]int64{}
	}
	for dtype, count := range other.byDtype {
		t.byDtype[dtype] += count
	}
	if other.head != nil {
		if t.head == nil {
			t.head = &tensorTotals{byDtype: map[string]int64{}}
		}
		t.head.add(*other.head)
	}
}

// withoutHead leaves the output head out, as the server does when it is tied to the embeddings.
func (t tensorTotals) withoutHead() tensorTotals {
	if t.head == nil {
		return t
	}
	out := tensorTotals{bytes: t.bytes - t.head.bytes, parameters: t.parameters - t.head.parameters, byDtype: map[string]int64{}}
	for dtype, count := range t.byDtype {
		if left := count - t.head.byDtype[dtype]; left > 0 {
			out.byDtype[dtype] = left
		}
	}
	return out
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
		totals.bytes += size
		totals.parameters += elements
		totals.byDtype[tensor.Dtype] += elements
		if strings.HasSuffix(name, outputHeadSuffix) {
			totals.head = &tensorTotals{bytes: size, parameters: elements, byDtype: map[string]int64{tensor.Dtype: elements}}
		}
	}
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
