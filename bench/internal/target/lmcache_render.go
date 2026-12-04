package target

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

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
	lmcacheServerHugepages     = lmcachePrefix + "l1_use_hugepages"
	lmcacheServerEngine        = lmcachePrefix + "engine_type"
	lmcacheServerMlock         = lmcachePrefix + "l1_mlock"
	lmcacheEngineBlend         = "blend"
	lmcacheConnectorMode       = KnobLMCacheTransferMode
	lmcacheConnectorIsolated   = lmcacheConnectorPrefix + "isolated_ipc"
	// The transfer modes, as both sides spell them.
	lmcacheModeLMCacheDriven = "lmcache_driven"
	lmcacheModeAuto          = "auto"
)

// LMCacheModeEngineDriven is the transfer mode where vLLM's worker copies KV
// between the GPU and LMCache's memory itself, as both sides spell it.
const LMCacheModeEngineDriven = "engine_driven"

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
	server, connector := Knobs{}, Knobs{}
	var problems []error
	if err := checkLMCacheServerURL(serverURL); err != nil {
		problems = append(problems, err)
	}
	for _, name := range sortedKnobNames(knobs) {
		value := knobs[name]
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

// LMCacheKnobPrefix starts every LMCache knob: its server's lmcache.<flag> and its connector's
// lmcache.mp.<key>.
const LMCacheKnobPrefix = lmcachePrefix

// IsLMCacheKnob reports whether name is an LMCache knob: a server flag of the
// catalog (lmcache.<flag>) or a connector setting (lmcache.mp.<key>).
func IsLMCacheKnob(name string) bool {
	if _, server := lmcacheKnobsByName()[name]; server {
		return true
	}
	_, connector := lmcacheConnectorSettings[name]
	return connector
}

// LMCacheCombinationProblem is why LMCache refuses a knob set's combination of
// its settings (lazy offload with partial chunks, mismatched transfer modes or
// isolated IPC), or nil. Other servers' knobs are ignored, so a tuning loop can
// rule a configuration out before it deploys one LMCache will not start.
func LMCacheCombinationProblem(knobs Knobs) error {
	server, connector := Knobs{}, Knobs{}
	for name, value := range knobs {
		switch {
		case strings.HasPrefix(name, lmcacheConnectorPrefix):
			connector[name] = value
		case strings.HasPrefix(name, lmcachePrefix):
			server[name] = value
		}
	}
	if len(server)+len(connector) == 0 {
		return nil
	}
	return errors.Join(lmcacheCombinationProblems(server, connector, false)...)
}

// renderLMCacheServerArgs spells server knobs as flags, in name order. A
// boolean false is the flag's negative spelling; a switch (store_true, off by
// default) is its flag when true and nothing when false. Choices, text and
// numbers are checked as LMCache checks them at boot.
func renderLMCacheServerArgs(knobs Knobs, sharedMemoryPool bool) ([]string, error) {
	catalog := lmcacheKnobsByName()
	var args []string
	var problems []error
	for _, required := range lmcacheRequiredKnobs {
		if _, set := knobs[required]; !set {
			problems = append(problems, fmt.Errorf("knob %q is required: LMCache's server does not start without %s", required, catalog[required].Flag))
		}
	}
	for _, name := range sortedKnobNames(knobs) {
		flag, known := catalog[name]
		if !known {
			problems = append(problems, lmcacheKnobProblem(name))
			continue
		}
		value := knobs[name]
		kind := knobKinds[flag.Kind]
		if on, isBool := value.(bool); isBool && (kind == knobBoolean || kind == knobSwitch) {
			switch {
			case on:
				args = append(args, flag.Flag)
			case kind == knobBoolean && len(flag.NegativeFlags) > 0:
				args = append(args, flag.NegativeFlags[0])
			}
			continue
		}
		if err := checkLMCacheServerValue(name, flag, value); err != nil {
			problems = append(problems, err)
			continue
		}
		rendered, err := renderFlag(name, flag.Flag, kind, value)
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

// lmcacheRequiredKnobs are the server flags LMCache will not start without
// (when no --l1-manager JSON is given, which servtuner never gives).
var lmcacheRequiredKnobs = []string{KnobLMCacheL1SizeGB, lmcachePrefix + "eviction_policy"}

// lmcacheRange is a number knob's bounds as LMCache checks them at boot.
type lmcacheRange struct {
	min, max float64
	// exclusiveMin refuses min itself.
	exclusiveMin bool
	reason       string
}

// lmcacheRanges are LMCache's own checks of its number flags and connector
// settings (LMCache 0.5.8's config validation). Every other number is checked
// to be at least 0, and every number below lmcacheMaxNumber, so it renders as
// a plain number, never in exponent form.
var lmcacheRanges = map[string]lmcacheRange{
	lmcachePrefix + "chunk_size":                               {min: 1, max: lmcacheMaxNumber, reason: "a chunk holds at least one token"},
	KnobLMCacheL1SizeGB:                                        {min: 0, max: lmcacheMaxNumber, exclusiveMin: true, reason: "the memory tier needs some memory"},
	lmcachePrefix + "max_workers":                              {min: 1, max: lmcacheMaxNumber, reason: "the server needs a worker"},
	lmcachePrefix + "max_gpu_workers":                          {min: 1, max: lmcacheMaxNumber, reason: "the GPU pool needs a worker"},
	lmcachePrefix + "max_cpu_workers":                          {min: 1, max: lmcacheMaxNumber, reason: "the CPU pool needs a worker"},
	lmcachePrefix + "eviction_ratio":                           {min: 0, max: 1, exclusiveMin: true, reason: "a share of the memory tier, above 0 and at most 1"},
	lmcachePrefix + "eviction_trigger_watermark":               {min: 0, max: 1, exclusiveMin: true, reason: "a share of the memory tier, above 0 and at most 1"},
	lmcacheConnectorPrefix + "lazy_offload_threshold":          {min: 1, max: lmcacheMaxNumber, reason: "a count of requests"},
	lmcacheConnectorPrefix + "lazy_offload_select_count":       {min: 1, max: lmcacheMaxNumber, reason: "a count of requests"},
	lmcacheConnectorPrefix + "lazy_offload_max_drain_per_step": {min: 1, max: lmcacheMaxNumber, reason: "a count of stores"},
	lmcacheConnectorPrefix + "mq_timeout":                      {min: 0, max: lmcacheMaxNumber, exclusiveMin: true, reason: "a timeout in seconds"},
	lmcacheConnectorPrefix + "heartbeat_interval":              {min: 0, max: lmcacheMaxNumber, exclusiveMin: true, reason: "an interval in seconds"},
}

// lmcacheMaxNumber bounds every LMCache number knob: below 1e15 a float64
// renders as plain digits and holds whole numbers exactly.
const lmcacheMaxNumber = 1e15

// lmcacheWorkerReapFloor is LMCache's smallest worker reap timeout, in seconds,
// besides 0 (never reap).
const lmcacheWorkerReapFloor = 30

// checkLMCacheNumber checks a number knob against its range.
func checkLMCacheNumber(name string, number float64) error {
	bounds, ranged := lmcacheRanges[name]
	if !ranged {
		bounds = lmcacheRange{min: 0, max: lmcacheMaxNumber, reason: "LMCache takes no negative values here"}
	}
	if name == lmcachePrefix+"worker_reap_timeout_seconds" && number != 0 && number < lmcacheWorkerReapFloor {
		return fmt.Errorf("knob %q: %v is below LMCache's %d s floor (0 never reaps)", name, number, lmcacheWorkerReapFloor)
	}
	if number < bounds.min || (bounds.exclusiveMin && number == bounds.min) || number > bounds.max {
		return fmt.Errorf("knob %q: %v is out of range: %s", name, number, bounds.reason)
	}
	return nil
}

// checkLMCacheServerValue checks a server knob's value as LMCache's argparse
// and config validation would: a listed choice, text with no whitespace or
// control characters (each value is one argument), a number in range.
func checkLMCacheServerValue(name string, flag vllmCatalogFlag, value spec.KnobValue) error {
	switch typed := value.(type) {
	case string:
		if len(flag.Choices) > 0 && !slices.Contains(flag.Choices, any(typed)) {
			choices := make([]string, len(flag.Choices))
			for i, choice := range flag.Choices {
				choices[i] = fmt.Sprint(choice)
			}
			return fmt.Errorf("knob %q: %q is not one of %s", name, typed, strings.Join(choices, ", "))
		}
		if strings.IndexFunc(typed, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return fmt.Errorf("knob %q: %q holds whitespace or a control character", name, typed)
		}
	case float64:
		return checkLMCacheNumber(name, typed)
	}
	return nil
}

// checkLMCacheServerURL checks the one server the connector reaches: one URL,
// tcp://host:port or host:port, with no comma (which the connector would read
// as several servers) or whitespace.
func checkLMCacheServerURL(url string) error {
	if !lmcacheServerURL.MatchString(url) {
		return fmt.Errorf("the LMCache server's URL %q must be one tcp://host:port or host:port, with no comma or whitespace", url)
	}
	return nil
}

// lmcacheServerURL is one server address: an optional scheme, a host and a port.
var lmcacheServerURL = regexp.MustCompile(`^([a-z][a-z0-9+.-]*://)?[A-Za-z0-9._\[\]:-]+:[0-9]{1,5}$`)

func sortedKnobNames(knobs Knobs) []string {
	names := make([]string, 0, len(knobs))
	for name := range knobs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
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
	for _, name := range sortedKnobNames(knobs) {
		value := knobs[name]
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
		if math.IsNaN(number) || math.IsInf(number, 0) || (setting.kind == spec.KnobKindInteger && number != math.Trunc(number)) {
			return fmt.Errorf("knob %q: LMCache takes a whole number, got %v", name, number)
		}
		return checkLMCacheNumber(name, number)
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
	if flag(connector, KnobLMCacheSaveUnfullChunk) && effective == LMCacheModeEngineDriven {
		problems = append(problems, fmt.Errorf("knob %q: LMCache saves partial chunks only with lmcache_driven transfer", KnobLMCacheSaveUnfullChunk))
	}
	if flag(server, lmcacheServerIsolatedIPC) != flag(connector, lmcacheConnectorIsolated) {
		problems = append(problems, fmt.Errorf("knobs %q and %q: isolated IPC must be the same on the server and the connector", lmcacheServerIsolatedIPC, lmcacheConnectorIsolated))
	}
	if sharedMemoryPool {
		if flag(server, lmcacheServerLazyL1) {
			problems = append(problems, fmt.Errorf("knob %q: a shared-memory pool needs the memory tier allocated up front; with lazy allocation LMCache silently drops the pool", lmcacheServerLazyL1))
		}
		if serverModes == lmcacheModeLMCacheDriven {
			problems = append(problems, fmt.Errorf("a shared-memory pool is for engine-driven transfer, and the server accepts only lmcache_driven (%q): set it to engine_driven or auto", lmcacheServerTransferModes))
		}
		if flag(server, lmcacheServerHugepages) {
			problems = append(problems, fmt.Errorf("knob %q: LMCache refuses hugepages with a shared-memory pool", lmcacheServerHugepages))
		}
	}
	if text(server, lmcacheServerEngine, "") == lmcacheEngineBlend && serverModes == LMCacheModeEngineDriven {
		problems = append(problems, fmt.Errorf("knobs %q (blend) and %q (engine_driven): LMCache's blend engine needs lmcache_driven transfer", lmcacheServerEngine, lmcacheServerTransferModes))
	}
	if flag(server, lmcacheServerMlock) {
		problems = append(problems, fmt.Errorf("knob %q: LMCache supports locking the memory tier on ROCm only, and servtuner runs LMCache with CUDA", lmcacheServerMlock))
	}
	return problems
}
