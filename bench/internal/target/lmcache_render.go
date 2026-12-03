package target

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// The connector servtuner renders for a managed LMCache: the one LMCache ships,
// not the copy vLLM vendors, so connector and server come from one release.
const (
	lmcacheConnector           = "LMCacheMPConnector"
	lmcacheConnectorModulePath = LMCacheShippedModulePrefix + "integration.vllm.lmcache_mp_connector"
	// lmcacheConnectorRole: vLLM both stores to and loads from LMCache.
	lmcacheConnectorRole = "kv_both"
	// lmcacheServerURLsKey is where LMCache's own connector reads the server.
	lmcacheServerURLsKey = lmcacheConnectorPrefix + "server_urls"
)

// The LMCache settings the combination checks read, by knob name.
const (
	lmcacheServerTransferModes = lmcachePrefix + "supported_transfer_mode"
	lmcacheServerIsolatedIPC   = lmcachePrefix + "isolated_ipc"
	lmcacheServerLazyL1        = lmcachePrefix + "l1_use_lazy"
	lmcacheConnectorMode       = lmcacheConnectorPrefix + "mp_transfer_mode"
	lmcacheConnectorIsolated   = lmcacheConnectorPrefix + "isolated_ipc"
	// The transfer modes, as both sides spell them.
	lmcacheModeLMCacheDriven = "lmcache_driven"
	lmcacheModeEngineDriven  = "engine_driven"
	lmcacheModeAuto          = "auto"
)

// LMCacheRender is a managed LMCache, rendered: the `lmcache server` arguments,
// and the --kv-transfer-config argument vLLM connects with.
type LMCacheRender struct {
	ServerArgs []string `json:"server_args"`
	VLLMArgs   []string `json:"vllm_args"`
}

// RenderLMCache renders LMCache knobs for a managed target: lmcache.<field>
// knobs as `lmcache server` flags (through LMCache's catalog, as SGLang's are),
// lmcache.mp.<key> knobs merged into one --kv-transfer-config for LMCache's own
// connector, which reaches the server at serverURL. With sharedMemoryPool (the
// deployer gives the server a named shared-memory segment for engine-driven
// transfer), lazy memory tier allocation is turned off, which the segment
// needs. Nobody writes the connector's JSON by hand on a managed target.
//
// Every problem is returned, each naming its knob: a knob that is not
// LMCache's, a value of the wrong type, and the combinations LMCache refuses,
// with its reason.
func RenderLMCache(knobs Knobs, serverURL string, sharedMemoryPool bool) (LMCacheRender, error) {
	if serverURL == "" {
		return LMCacheRender{}, errors.New("the LMCache server's URL is required: the connector has nowhere to connect")
	}
	server, connector := Knobs{}, Knobs{}
	var problems []error
	for name, value := range knobs {
		switch {
		case strings.HasPrefix(name, lmcacheConnectorPrefix):
			connector[name] = value
		case strings.HasPrefix(name, lmcachePrefix):
			server[name] = value
		default:
			problems = append(problems, fmt.Errorf("knob %q is not an LMCache knob", name))
		}
	}
	problems = append(problems, lmcacheCombinationProblems(server, connector, sharedMemoryPool)...)
	serverArgs, err := renderLMCacheServerArgs(server, sharedMemoryPool)
	if err != nil {
		problems = append(problems, err)
	}
	config, err := renderKVTransferConfig(connector, serverURL)
	if err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return LMCacheRender{}, errors.Join(problems...)
	}
	if serverArgs == nil {
		serverArgs = []string{}
	}
	return LMCacheRender{ServerArgs: serverArgs, VLLMArgs: []string{kvTransferConfigFlag + "=" + config}}, nil
}

var lmcacheKnobsByName = sync.OnceValue(func() map[string]vllmCatalogFlag {
	file, err := readLMCacheCatalog()
	if err != nil {
		panic(err) // embedded and tested
	}
	knobs := map[string]vllmCatalogFlag{}
	for _, flag := range file.Flags {
		if isLMCacheCatalogKnob(flag) {
			knobs[lmcachePrefix+flag.Dest] = flag
		}
	}
	return knobs
})

// renderLMCacheServerArgs spells server knobs as flags, in name order. A
// boolean false is the flag's negative spelling, or nothing when false is the
// flag's default.
func renderLMCacheServerArgs(knobs Knobs, sharedMemoryPool bool) ([]string, error) {
	names := make([]string, 0, len(knobs))
	for name := range knobs {
		names = append(names, name)
	}
	sort.Strings(names)
	catalog := lmcacheKnobsByName()
	var args []string
	var problems []error
	for _, name := range names {
		flag, known := catalog[name]
		if !known {
			problems = append(problems, lmcacheKnobProblem(name))
			continue
		}
		kind := knobKinds[flag.Kind]
		if on, isBool := knobs[name].(bool); kind == knobBoolean && isBool && !on {
			switch {
			case len(flag.NegativeFlags) > 0:
				args = append(args, flag.NegativeFlags[0])
			case flag.Default != false:
				problems = append(problems, fmt.Errorf("knob %q cannot be false: LMCache's %s has no off spelling", name, flag.Flag))
			}
			continue
		}
		rendered, err := renderFlag(name, flag.Flag, kind, knobs[name])
		if err != nil {
			problems = append(problems, err)
			continue
		}
		args = append(args, rendered...)
	}
	if _, set := knobs[lmcacheServerLazyL1]; sharedMemoryPool && !set {
		args = append(args, catalog[lmcacheServerLazyL1].NegativeFlags[0])
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return args, nil
}

func lmcacheKnobProblem(name string) error {
	field := strings.TrimPrefix(name, lmcachePrefix)
	if lmcacheOwnedFields[field] || IsSecretName(field) || slices.ContainsFunc(lmcacheOwnedPrefixes, func(prefix string) bool { return strings.HasPrefix(field, prefix) }) {
		return fmt.Errorf("knob %q is not a knob: servtuner sets --%s itself, or it is out of scope", name, strings.ReplaceAll(field, "_", "-"))
	}
	return fmt.Errorf("knob %q is not a known LMCache server knob", name)
}

// renderKVTransferConfig is the --kv-transfer-config JSON for LMCache's own
// connector: its name, module, role, the server's URL and the connector knobs.
// encoding/json orders the keys, so the same knobs give the same argument.
func renderKVTransferConfig(knobs Knobs, serverURL string) (string, error) {
	extra := map[string]any{lmcacheServerURLsKey: serverURL}
	var problems []error
	for name, value := range knobs {
		setting, known := lmcacheConnectorSettings[name]
		if !known {
			reason := "not a known LMCache connector setting"
			if lmcacheConnectorNotKnobs[name] {
				reason = "servtuner sets it, or the connector works it out"
			}
			problems = append(problems, fmt.Errorf("knob %q is not a knob: %s", name, reason))
			continue
		}
		if err := checkLMCacheSetting(name, setting, value); err != nil {
			problems = append(problems, err)
			continue
		}
		extra[name] = value
	}
	if len(problems) > 0 {
		return "", errors.Join(problems...)
	}
	encoded, err := json.Marshal(map[string]any{
		"kv_connector": lmcacheConnector, "kv_connector_module_path": lmcacheConnectorModulePath,
		"kv_role": lmcacheConnectorRole, "kv_connector_extra_config": extra,
	})
	return string(encoded), err
}

// checkLMCacheSetting checks a connector knob's value against its kind.
func checkLMCacheSetting(name string, setting lmcacheConnectorSetting, value spec.KnobValue) error {
	switch setting.kind {
	case spec.KnobKindBoolean:
		if _, ok := value.(bool); !ok {
			return wrongType(name, "a boolean", value)
		}
	case spec.KnobKindInteger, spec.KnobKindNumber:
		number, ok := value.(float64)
		if !ok {
			return wrongType(name, "a number", value)
		}
		if setting.kind == spec.KnobKindInteger && number != float64(int64(number)) {
			return fmt.Errorf("knob %q: LMCache takes a whole number, got %v", name, number)
		}
	case spec.KnobKindChoice:
		text, ok := value.(string)
		if !ok {
			return wrongType(name, "a string", value)
		}
		if !slices.Contains(setting.choices, text) {
			return fmt.Errorf("knob %q: %q is not one of %s", name, text, strings.Join(setting.choices, ", "))
		}
	}
	return nil
}

// lmcacheCombinationProblems are the combinations LMCache refuses at boot, each
// with its reason, read with LMCache's own defaults for what is not set.
func lmcacheCombinationProblems(server, connector Knobs, sharedMemoryPool bool) []error {
	text := func(knobs Knobs, name, fallback string) string {
		if value, ok := knobs[name].(string); ok {
			return value
		}
		return fallback
	}
	flag := func(knobs Knobs, name string) bool {
		on, _ := knobs[name].(bool)
		return on
	}
	var problems []error
	if flag(connector, KnobLMCacheLazyOffload) && flag(connector, KnobLMCacheSaveUnfullChunk) {
		problems = append(problems, fmt.Errorf("knobs %q and %q: LMCache refuses saving partial chunks with lazy offload", KnobLMCacheLazyOffload, KnobLMCacheSaveUnfullChunk))
	}
	serverModes := text(server, lmcacheServerTransferModes, lmcacheModeLMCacheDriven) // LMCache's default
	mode := text(connector, lmcacheConnectorMode, lmcacheModeAuto)                    // the connector's default
	// auto picks lmcache_driven on CUDA, so it needs a server that accepts it.
	effective := mode
	if mode == lmcacheModeAuto {
		effective = lmcacheModeLMCacheDriven
	}
	if serverModes != lmcacheModeAuto && serverModes != effective {
		problems = append(problems, fmt.Errorf("knobs %q (%s) and %q (%s): the connector's transfer mode must be one the server accepts (auto picks %s on CUDA)",
			lmcacheConnectorMode, mode, lmcacheServerTransferModes, serverModes, lmcacheModeLMCacheDriven))
	}
	if flag(connector, KnobLMCacheSaveUnfullChunk) && effective == lmcacheModeEngineDriven {
		problems = append(problems, fmt.Errorf("knob %q: LMCache saves partial chunks only with lmcache_driven transfer", KnobLMCacheSaveUnfullChunk))
	}
	if flag(server, lmcacheServerIsolatedIPC) != flag(connector, lmcacheConnectorIsolated) {
		problems = append(problems, fmt.Errorf("knobs %q and %q: isolated IPC must be the same on the server and the connector", lmcacheServerIsolatedIPC, lmcacheConnectorIsolated))
	}
	if flag(server, lmcacheServerLazyL1) && sharedMemoryPool {
		problems = append(problems, fmt.Errorf("knob %q: a shared-memory pool needs the memory tier allocated up front, and LMCache refuses lazy allocation with one", lmcacheServerLazyL1))
	}
	return problems
}
