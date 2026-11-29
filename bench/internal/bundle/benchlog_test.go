package bundle

import (
	"bytes"
	"testing"
)

func TestLogTailKeepsOnlyTheEnd(t *testing.T) {
	var tail LogTail
	if _, err := tail.Write(bytes.Repeat([]byte("a"), MaxBenchLogBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := tail.Write([]byte("the end\n")); err != nil {
		t.Fatal(err)
	}
	kept := tail.Bytes()
	if len(kept) != MaxBenchLogBytes || !bytes.HasSuffix(kept, []byte("the end\n")) {
		t.Fatalf("kept %d bytes, ending %q", len(kept), kept[len(kept)-10:])
	}
}
