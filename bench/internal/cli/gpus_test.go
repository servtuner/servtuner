package cli

import (
	"encoding/json"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func TestGpusPrintsTheCatalog(t *testing.T) {
	result := run("gpus")
	if result.code != 0 {
		t.Fatalf("exit %d: %s", result.code, result.stderr)
	}
	var catalog spec.GpuCatalog
	if err := json.Unmarshal([]byte(result.stdout), &catalog); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(spec.SchemaGpuCatalog, []byte(result.stdout)); err != nil {
		t.Fatalf("the output breaks its schema: %v", err)
	}
	if len(catalog.Gpus) < 30 {
		t.Errorf("%d classes", len(catalog.Gpus))
	}
}
