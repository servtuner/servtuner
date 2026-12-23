package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/servtuner/servtuner/bench/internal/modelsize"
	"github.com/servtuner/servtuner/bench/internal/pipeline"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

func newModelSizeCommand(streams streams) *cobra.Command {
	var requestPath, secretsDirFlag, caFile string
	command := &cobra.Command{
		Use:   "model-size --input <model-size-request.json>",
		Short: "Read a model's weight size and KV cache shape without downloading its weights",
		Long: "Reads config.json and the safetensors headers of a model from Hugging Face, a mirror " +
			"(an HF_ENDPOINT-compatible server) or an S3-compatible store, and writes model-size-result.json " +
			"to standard output: the weights' bytes and parameter counts, and the KV cache one token takes. A " +
			"source that cannot be read (a claim, gs:// or az://, a gated model without a token) is a result " +
			"with its reason. Secrets are read from --secrets-dir as servtuner run reads them. Exits 0 whenever " +
			"it answered, and 2 for a bad argument or an invalid request.",
		Args: fileFlagOnly("input"),
		RunE: func(command *cobra.Command, _ []string) error {
			return modelSize(command.Context(), streams, requestPath, secretsDirFlag, caFile)
		},
	}
	set := command.Flags()
	set.StringVar(&requestPath, "input", "", "the request (model-size-request.schema.json)")
	set.StringVar(&secretsDirFlag, "secrets-dir", "", "directory where the Secrets the request names are, one subdirectory per Secret (default: $SERVTUNER_SECRETS_DIR, else "+pipeline.DefaultSecretsDir+")")
	set.StringVar(&caFile, "tls-ca-file", "", "an extra CA bundle for a mirror or store with a private CA (the system pool, with SSL_CERT_FILE, is always trusted)")
	_ = command.MarkFlagRequired("input")
	return command
}

func modelSize(ctx context.Context, streams streams, requestPath, secretsDirFlag, caFile string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	request, err := readValidated[spec.ModelSizeRequest](requestPath, spec.SchemaModelSizeRequest)
	if err != nil {
		return usageError(err)
	}
	dir := secretsDir(secretsDirFlag)
	result, err := modelsize.Read(ctx, request, modelsize.Options{
		ReadSecret: func(name, key string) (string, error) { return pipeline.ReadSecret(dir, name, key) },
		CAFile:     caFile,
	})
	if err != nil {
		return usageError(err)
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return failure(fmt.Errorf("encode the model size: %w", err))
	}
	if err := spec.Validate(spec.SchemaModelSizeResult, encoded); err != nil {
		return failure(fmt.Errorf("the model size breaks its schema: %w", err))
	}
	_, err = streams.out.Write(append(encoded, '\n'))
	return err
}
