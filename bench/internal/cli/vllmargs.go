package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

func newVLLMArgsCommand(streams streams) *cobra.Command {
	var knobsPath string
	command := &cobra.Command{
		Use:   "vllm-args --knobs <knobs.json>",
		Short: "Print the vLLM container args for a knob set, as JSON",
		Long: "Reads a JSON object of vLLM knobs (vllm.max_num_seqs: 256, ...) and prints the " +
			"container args that set them, as a JSON array, through the same table that captures " +
			"knobs from a pod's args, so the args always capture back as the same knobs. The api's " +
			"deployer uses it for managed targets. Exits 2 listing every " +
			"knob it cannot spell.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			knobs, err := readKnobsFile(knobsPath)
			if err != nil {
				return err
			}
			args, err := target.RenderVLLMArgs(knobs)
			if err != nil {
				return usageError(err)
			}
			if args == nil {
				args = []string{}
			}
			return printJSON(streams, args)
		},
	}
	command.Flags().StringVar(&knobsPath, "knobs", "", "path to a JSON object of vLLM knobs")
	_ = command.MarkFlagRequired("knobs")
	return command
}

func newServerArgsCommand(streams streams) *cobra.Command {
	var knobsPath, server string
	command := &cobra.Command{
		Use:   "server-args --server vllm|sglang --knobs <knobs.json>",
		Short: "Print a model server's container args for a knob set, as JSON",
		Long: "Reads a JSON object of knobs (vllm.max_num_seqs: 256, or sglang.mem_fraction_static: 0.8) " +
			"and prints the server args that set them, as a JSON array: through vLLM's knob table, as " +
			"vllm-args does, or through SGLang's catalog. The api's deployer uses it for managed " +
			"targets. Exits 2 listing every knob it cannot spell.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			render := target.RenderVLLMArgs
			switch server {
			case string(spec.KnobCatalogServerVllm):
			case string(spec.KnobCatalogServerSglang):
				render = target.RenderSGLangArgs
			default:
				return usageError(fmt.Errorf("--server %q: vllm or sglang", server))
			}
			knobs, err := readKnobsFile(knobsPath)
			if err != nil {
				return err
			}
			args, err := render(knobs)
			if err != nil {
				return usageError(err)
			}
			if args == nil {
				args = []string{}
			}
			return printJSON(streams, args)
		},
	}
	command.Flags().StringVar(&server, "server", string(spec.KnobCatalogServerVllm), "the model server: vllm or sglang")
	command.Flags().StringVar(&knobsPath, "knobs", "", "path to a JSON object of knobs")
	_ = command.MarkFlagRequired("knobs")
	return command
}

func newLMCacheArgsCommand(streams streams) *cobra.Command {
	var knobsPath, serverURL string
	var sharedMemoryPool bool
	command := &cobra.Command{
		Use:   "lmcache-args --knobs <knobs.json> --server-url <url> [--shared-memory-pool]",
		Short: "Print a managed LMCache's server args and vLLM's connector arg, as JSON",
		Long: "Reads a JSON object of LMCache knobs (lmcache.l1_size_gb: 20, lmcache.mp.lazy_offload: true) " +
			"and prints {server_args, vllm_args}: the lmcache server flags that set the lmcache.* knobs, and " +
			"the one --kv-transfer-config vLLM connects with, LMCache's own connector reaching --server-url " +
			"with the lmcache.mp.* knobs. --shared-memory-pool says the server gets a shared-memory segment " +
			"for engine-driven transfer, so lazy memory allocation is turned off. The api's deployer uses it " +
			"for managed targets. Exits 2 listing every knob it cannot spell and every combination LMCache refuses.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			knobs, err := readKnobsFile(knobsPath)
			if err != nil {
				return err
			}
			rendered, err := target.RenderLMCache(knobs, serverURL, sharedMemoryPool)
			if err != nil {
				return usageError(err)
			}
			return printJSON(streams, rendered)
		},
	}
	command.Flags().StringVar(&knobsPath, "knobs", "", "path to a JSON object of LMCache knobs")
	command.Flags().StringVar(&serverURL, "server-url", "", "where vLLM's connector reaches the LMCache server, for example tcp://127.0.0.1:6555")
	command.Flags().BoolVar(&sharedMemoryPool, "shared-memory-pool", false, "the server gets a shared-memory segment for engine-driven transfer")
	_ = command.MarkFlagRequired("knobs")
	_ = command.MarkFlagRequired("server-url")
	return command
}

// readKnobsFile reads a JSON object of knob values; a problem is a usage error.
func readKnobsFile(path string) (target.Knobs, error) {
	document, err := os.ReadFile(path)
	if err != nil {
		return nil, usageError(fmt.Errorf("read knobs: %w", err))
	}
	var knobs map[string]spec.KnobValue
	if err := json.Unmarshal(document, &knobs); err != nil {
		return nil, usageError(fmt.Errorf("knobs must be a JSON object of knob values: %w", err))
	}
	return target.Knobs(knobs), nil
}

// printJSON writes a value as one line of JSON.
func printJSON(streams streams, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return failure(fmt.Errorf("encode: %w", err))
	}
	_, err = fmt.Fprintln(streams.out, string(encoded))
	return err
}
