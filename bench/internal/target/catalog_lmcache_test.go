package target

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestLMCacheCatalogIsAValidKnobCatalog: the catalog servtuner knobs --server
// lmcache prints passes the knob catalog schema, server flags and connector
// settings alike.
func TestLMCacheCatalogIsAValidKnobCatalog(t *testing.T) {
	catalog, err := LMCacheKnobCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Server != spec.KnobCatalogServerLmcache || catalog.Version == "" || len(catalog.Commit) != 40 {
		t.Fatalf("catalog header: %s %s %s", catalog.Server, catalog.Version, catalog.Commit)
	}
	document, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate("knob-catalog", document); err != nil {
		t.Fatalf("the LMCache catalog breaks its schema: %v", err)
	}
}

// TestLMCacheOwnedFieldsAreNotKnobs: where the server listens, the metrics,
// paths, remote code and multi-server flags are spellings, never knobs; the
// memory tier and eviction are knobs.
func TestLMCacheOwnedFieldsAreNotKnobs(t *testing.T) {
	catalog, err := LMCacheKnobCatalog()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]spec.KnobDescription{}
	for _, knob := range catalog.Knobs {
		if _, twice := names[knob.Name]; twice {
			t.Errorf("%s is described twice", knob.Name)
		}
		names[knob.Name] = knob
		field := strings.TrimPrefix(knob.Name, lmcachePrefix)
		if lmcacheOwnedFields[field] || IsSecretName(field) || strings.HasPrefix(field, "p2p_") || strings.HasPrefix(field, "coordinator_") {
			t.Errorf("%s is servtuner's, a secret or multi-server, not a knob", knob.Name)
		}
	}
	other := strings.Join(catalog.OtherFlags, " ")
	for _, spelling := range []string{"--host", "--port", "--http-port", "--api-key-file", "--l2-adapter", "--run-script-api-enabled", "--p2p-advertise-url"} {
		if !strings.Contains(other, spelling) {
			t.Errorf("other_flags lacks %s", spelling)
		}
	}
	for name, kind := range map[string]spec.KnobKind{
		"lmcache.l1_size_gb": spec.KnobKindNumber, "lmcache.chunk_size": spec.KnobKindInteger,
		"lmcache.eviction_policy": spec.KnobKindChoice, "lmcache.mp.lazy_offload": spec.KnobKindBoolean,
		"lmcache.mp.mp_transfer_mode": spec.KnobKindChoice,
	} {
		if knob, ok := names[name]; !ok || knob.Kind != kind {
			t.Errorf("%s: %+v, want a %s knob", name, knob, kind)
		}
	}
	if transfer := names["lmcache.mp.mp_transfer_mode"]; transfer.Default != "auto" || transfer.Flag != "" {
		t.Errorf("mp_transfer_mode: default %v, flag %q; want auto from LMCache's source and no flag", transfer.Default, transfer.Flag)
	}
}

// TestLMCacheOwnedFieldsExist: every owned field names a flag of the pinned
// version, so a renamed one is noticed instead of becoming a knob silently.
func TestLMCacheOwnedFieldsExist(t *testing.T) {
	file, err := readLMCacheCatalog()
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	for _, flag := range file.Flags {
		fields[flag.Dest] = true
	}
	for field := range lmcacheOwnedFields {
		if !fields[field] {
			t.Errorf("owned field %s is not a flag of LMCache %s", field, file.LMCacheVersion)
		}
	}
	for name := range lmcacheKnobLabels {
		if !fields[strings.TrimPrefix(name, lmcachePrefix)] {
			t.Errorf("labelled knob %s is not a flag of LMCache %s", name, file.LMCacheVersion)
		}
	}
}

// TestLMCacheConnectorKeysFollowThePinnedVersion: every connector key LMCache's
// source names is a knob or deliberately not one, and every knob is a key the
// source names, so a key added or removed by a new LMCache release fails here.
func TestLMCacheConnectorKeysFollowThePinnedVersion(t *testing.T) {
	file, err := readLMCacheCatalog()
	if err != nil {
		t.Fatal(err)
	}
	inSource := map[string]bool{}
	for _, key := range file.ConnectorKeys {
		inSource[key.Key] = true
		_, knob := lmcacheConnectorSettings[key.Key]
		if !knob && !lmcacheConnectorNotKnobs[key.Key] {
			t.Errorf("connector key %s in LMCache %s is neither a knob nor listed as not one", key.Key, file.LMCacheVersion)
		}
	}
	for key := range lmcacheConnectorSettings {
		if !inSource[key] {
			t.Errorf("connector knob %s is not a key LMCache %s names", key, file.LMCacheVersion)
		}
		if !strings.HasPrefix(key, lmcacheConnectorPrefix) {
			t.Errorf("connector knob %s lacks the lmcache.mp. prefix", key)
		}
	}
	for key := range lmcacheConnectorNotKnobs {
		if !inSource[key] {
			t.Errorf("listed non-knob %s is not a key LMCache %s names", key, file.LMCacheVersion)
		}
	}
}
