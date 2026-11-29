package bundle

import (
	"bytes"
	"testing"
)

func TestLogTailKeepsOnlyTheEndFromAWholeLine(t *testing.T) {
	var tail LogTail
	line := []byte("an old line of the log\n")
	for written := 0; written < 3*MaxBenchLogBytes; written += len(line) {
		if _, err := tail.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tail.Write([]byte("the end\n")); err != nil {
		t.Fatal(err)
	}
	kept := tail.Bytes()
	if len(kept) > MaxBenchLogBytes || !bytes.HasSuffix(kept, []byte("the end\n")) {
		t.Fatalf("kept %d bytes, ending %q", len(kept), kept[len(kept)-10:])
	}
	if !bytes.HasPrefix(kept, line) {
		t.Fatalf("kept starts mid-line: %q", kept[:20])
	}
}

func TestLogTailKeepsAShortLogWhole(t *testing.T) {
	var tail LogTail
	_, _ = tail.Write([]byte("one\ntwo"))
	if got := string(tail.Bytes()); got != "one\ntwo" {
		t.Fatalf("got %q", got)
	}
}
