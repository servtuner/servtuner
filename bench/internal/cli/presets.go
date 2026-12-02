package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

func newPresetsCommand(streams streams) *cobra.Command {
	return &cobra.Command{
		Use:   "presets",
		Short: "Print the workload presets built into this bench, as JSON",
		Long: "Prints every workload preset embedded in this binary as a " +
			"JSON array of WorkloadPreset documents, sorted by name and version, with a start rate " +
			"for every GPU class in the catalog (servtuner gpus): the preset's own, else one read off " +
			"its given classes by memory bandwidth and marked scaled_from. The api serves them at " +
			"GET /workload-presets, so the catalog has one source.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return printCatalog(streams, "presets", spec.WorkloadPresetsWithHints)
		},
	}
}

func newGpusCommand(streams streams) *cobra.Command {
	return &cobra.Command{
		Use:   "gpus",
		Short: "Print the GPU classes built into this bench, as JSON",
		Long: "Prints the GPU catalog embedded in this binary (schema/gpus.yaml) as one GpuCatalog " +
			"document: each class's memory and peak memory bandwidth as its vendor publishes them, " +
			"with the source.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return printCatalog(streams, "GPU catalog", spec.LoadGpuCatalog)
		},
	}
}

func newSpacesCommand(streams streams) *cobra.Command {
	return &cobra.Command{
		Use:   "spaces",
		Short: "Print the starting search spaces built into this bench, as JSON",
		Long: "Prints every starting search space embedded in this binary (schema/search-spaces) " +
			"as a JSON array of SearchSpaceTemplate documents, sorted by name and version. The api serves " +
			"them at GET /search-spaces for New session, so the catalog has one source.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return printCatalog(streams, "search spaces", spec.SearchSpaceTemplates)
		},
	}
}

func newKnobsCommand(streams streams) *cobra.Command {
	server := string(spec.KnobCatalogServerVllm)
	command := &cobra.Command{
		Use:   "knobs [--server vllm|sglang|lmcache]",
		Short: "Print every flag of a model server as a knob, with the server's own description and limits, as JSON",
		Long: "Prints a knob catalog embedded in this binary as one KnobCatalog document: every " +
			"flag of vllm serve (the default), of SGLang's server (--server sglang) or of the LMCache server " +
			"vLLM can attach to (--server lmcache, with its connector's lmcache.mp.* settings) that is a knob, with " +
			"its label, kind, default, choices and limits, read from the server's source at the pinned " +
			"version, marking the knobs servtuner captures and tunes. The api serves it at " +
			"GET /knobs[?server=sglang|lmcache], so each catalog has one source.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return printCatalog(streams, "knob catalog", func() (spec.KnobCatalog, error) {
				return target.KnobCatalogFor(spec.KnobCatalogServer(server))
			})
		},
	}
	command.Flags().StringVar(&server, "server", server, "the server: vllm, sglang or lmcache")
	return command
}

// printCatalog writes an embedded catalog as one JSON line.
func printCatalog[Document any](streams streams, what string, load func() (Document, error)) error {
	catalog, err := load()
	if err != nil {
		return failure(fmt.Errorf("read the embedded %s: %w", what, err))
	}
	encoded, err := json.Marshal(catalog)
	if err != nil {
		return failure(fmt.Errorf("encode %s: %w", what, err))
	}
	_, err = fmt.Fprintln(streams.out, string(encoded))
	return err
}
