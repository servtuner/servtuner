package modelsize

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/storage"
	"github.com/servtuner/servtuner/bench/internal/storage/s3test"
)

// An air-gapped install keeps the model in its own S3-compatible store: the
// files are read from there with the keys from a Secret.
func TestReadsAModelFromAnS3CompatibleStore(t *testing.T) {
	endpoint := s3test.RustFS(t)
	s3test.CreateBucket(t, endpoint, "models")
	store, err := storage.NewS3Store(context.Background(), storage.S3Config{
		Endpoint: endpoint, Region: s3test.Region, Bucket: "models", Prefix: "qwen3-8b", ForcePathStyle: true,
		CredentialsSource: storage.CredentialsSecret, Getenv: s3test.Getenv,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range shardedQwen(t) {
		if err := store.Put(context.Background(), name, bytes.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	uri, plain := "s3://models/qwen3-8b", false
	request := spec.ModelSizeRequest{Model: "Qwen/Qwen3-8B", Source: spec.ModelSizeSource{
		Kind: spec.ModelSizeSourceKindObjectStore, Uri: &uri, Endpoint: &endpoint, Tls: &plain,
		Credentials: &spec.ModelSizeStoreKeys{Secret: "model-store"},
	}}
	keys := map[string]string{"access_key_id": s3test.AccessKey, "secret_access_key": s3test.SecretKey}
	readSecret := func(name, key string) (string, error) {
		if name != "model-store" {
			t.Errorf("read secret %s", name)
		}
		return keys[key], nil
	}
	result := readFrom(t, request, Options{ReadSecret: readSecret})
	if !result.Readable || *result.WeightsBytes != 3000 || result.KvCache.BytesPerToken != 147456 {
		t.Fatalf("result %+v", result)
	}
	if !strings.Contains(result.Source.Location, endpoint) {
		t.Errorf("location %q", result.Source.Location)
	}
	// A wrong prefix has no config.json, and says so.
	missing := "s3://models/nothing-here"
	request.Source.Uri = &missing
	if result := readFrom(t, request, Options{ReadSecret: readSecret}); result.Readable || !strings.Contains(*result.Reason, "has no config.json") {
		t.Fatalf("empty prefix: %+v", result)
	}
}
