package bundle

import (
	"bytes"
	"sync"
)

// MaxBenchLogBytes bounds bench.log at 1 MiB: the end of a run's log is where its problems are,
// and a long ladder at a high rate must not grow the bundle without bound.
const MaxBenchLogBytes = 1 << 20

// LogTail keeps the last MaxBenchLogBytes written to it. It is an io.Writer for a run's log
// handler, and Bytes is what finalize writes as bench.log. Safe for concurrent writers.
type LogTail struct {
	mu   sync.Mutex
	data []byte
}

// Write keeps p. The buffer may grow to twice the cap before the oldest bytes are dropped, so a
// write past the cap costs no copy of the whole log.
func (t *LogTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if len(t.data) > 2*MaxBenchLogBytes {
		t.data = append([]byte(nil), lastWholeLines(t.data)...)
	}
	return len(p), nil
}

// Bytes is a copy of the last MaxBenchLogBytes at most, starting at a whole line when it was cut.
func (t *LogTail) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), lastWholeLines(t.data)...)
}

// lastWholeLines is the end of data within MaxBenchLogBytes, from the first whole line when cut.
func lastWholeLines(data []byte) []byte {
	over := len(data) - MaxBenchLogBytes
	if over <= 0 {
		return data
	}
	kept := data[over:]
	if data[over-1] == '\n' {
		return kept
	}
	if newline := bytes.IndexByte(kept, '\n'); newline >= 0 {
		return kept[newline+1:]
	}
	return kept
}
