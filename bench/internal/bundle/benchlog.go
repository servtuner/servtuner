package bundle

import "sync"

// MaxBenchLogBytes bounds bench.log: the end of a run's log is where its problems are, and a
// long ladder at a high rate must not grow the bundle without bound.
const MaxBenchLogBytes = 1 << 20

// LogTail keeps the last MaxBenchLogBytes written to it. It is an io.Writer for a run's log
// handler, and Bytes is what finalize writes as bench.log. Safe for concurrent writers.
type LogTail struct {
	mu   sync.Mutex
	data []byte
}

// Write keeps p, dropping the oldest bytes past MaxBenchLogBytes.
func (t *LogTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - MaxBenchLogBytes; over > 0 {
		t.data = append([]byte(nil), t.data[over:]...)
	}
	return len(p), nil
}

// Bytes is a copy of what is kept.
func (t *LogTail) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.data...)
}
