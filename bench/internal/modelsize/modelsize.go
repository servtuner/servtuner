// Package modelsize reads a model's size without its weights: config.json for
// the KV cache's shape, and the safetensors headers for the weights' bytes and
// parameter counts. It reads from where a managed server's weights come from
// (Hugging Face, a mirror, an S3-compatible store), so it works air-gapped
// with a mirror or a store. Whatever it cannot read, it says why; it never guesses.
package modelsize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/storage"
	"github.com/servtuner/servtuner/bench/internal/tlsconfig"
)

// Defaults for the request's optional fields.
const (
	defaultRevision    = "main"
	defaultTokenKey    = "token"
	defaultAccessKey   = "access_key_id"
	defaultSecretKey   = "secret_access_key"
	defaultStoreRegion = "us-east-1" // S3-compatible stores ignore it; AWS buckets elsewhere need theirs
)

// modelID is a Hugging Face repository name, optionally under an org: it goes
// into the URL path, so nothing else (no "..", no query) is let through.
var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)?$`)

// maxConfigBytes caps config.json and the index; real ones are a few KiB to a few MiB.
const maxConfigBytes = 16 << 20

// headerReads is how many safetensors headers are read at once: a large model
// has dozens of shards, each a separate request.
const headerReads = 8

// Options are what the command line adds to the request.
type Options struct {
	// ReadSecret returns one key of a Secret the request names.
	ReadSecret func(secretName, key string) (string, error)
	// CAFile is an extra CA bundle for a mirror or store with a private CA.
	CAFile string
	// Getenv reads AWS_REGION; os.Getenv when nil.
	Getenv func(string) string
}

// unreadable is a reason for people, returned as the result's reason.
type unreadable struct{ reason string }

func (u unreadable) Error() string { return u.reason }

func cannot(format string, args ...any) error { return unreadable{fmt.Sprintf(format, args...)} }

// Read answers the request. A source that cannot be read is a result
// (readable false, with the reason), not an error; an error means the request
// itself is wrong (a TLS setting that contradicts its URL).
func Read(ctx context.Context, request spec.ModelSizeRequest, options Options) (spec.ModelSizeResult, error) {
	result := spec.ModelSizeResult{Model: request.Model, Source: spec.ModelSizeLocation{Kind: request.Source.Kind, Location: location(request.Source)}}
	reader, err := newReader(ctx, request, options)
	if err == nil {
		err = read(ctx, reader, &result, request, options)
	}
	var reason unreadable
	switch {
	case err == nil:
		result.Readable = true
	case errors.As(err, &reason):
		result.Reason = &reason.reason
	default:
		return spec.ModelSizeResult{}, err
	}
	return result, nil
}

// location names where the files are, without credentials.
func location(source spec.ModelSizeSource) string {
	switch source.Kind {
	case spec.ModelSizeSourceKindHub:
		return HubEndpoint
	case spec.ModelSizeSourceKindMirror:
		return deref(source.Endpoint)
	case spec.ModelSizeSourceKindObjectStore:
		if source.Endpoint != nil {
			return deref(source.Uri) + " at " + *source.Endpoint
		}
		return deref(source.Uri)
	default:
		return "claim " + deref(source.Claim)
	}
}

func newReader(ctx context.Context, request spec.ModelSizeRequest, options Options) (fileReader, error) {
	source := request.Source
	switch source.Kind {
	case spec.ModelSizeSourceKindPvc:
		return nil, cannot("The weights are on the claim %s, which only the server's pod mounts.", deref(source.Claim))
	case spec.ModelSizeSourceKindObjectStore:
		return newS3Reader(ctx, source, options)
	}
	if !modelID.MatchString(request.Model) {
		return nil, cannot("%q is not a Hugging Face model ID (org/name).", request.Model)
	}
	endpoint, useTLS := HubEndpoint, true
	if source.Kind == spec.ModelSizeSourceKindMirror {
		endpoint, useTLS = deref(source.Endpoint), deref(source.Tls)
	}
	client, err := newHTTPClient(tlsconfig.Hop{Name: string(source.Kind), TLS: useTLS, URL: endpoint, CAFile: caFileFor(useTLS, options.CAFile)})
	if err != nil {
		return nil, err
	}
	token := ""
	if request.HfToken != nil {
		key := defaultTokenKey
		if request.HfToken.Key != nil {
			key = *request.HfToken.Key
		}
		if token, err = options.ReadSecret(request.HfToken.Secret, key); err != nil {
			return nil, cannot("The Hugging Face token could not be read: %v.", err)
		}
	}
	revision := defaultRevision
	if request.Revision != nil {
		revision = *request.Revision
	}
	return httpReader{client: client, endpoint: endpoint, model: request.Model, revision: revision, token: token}, nil
}

// caFileFor passes a private CA only to a TLS hop: a plain one takes none.
func caFileFor(useTLS bool, caFile string) string {
	if useTLS {
		return caFile
	}
	return ""
}

func newS3Reader(ctx context.Context, source spec.ModelSizeSource, options Options) (fileReader, error) {
	uri := deref(source.Uri)
	if !strings.HasPrefix(uri, storage.S3Scheme) {
		return nil, cannot("%s is not readable yet: servtuner reads model files from s3:// stores only.", uri)
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return nil, fmt.Errorf("object store uri %q: %w", uri, err)
	}
	getenv := options.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	region := deref(source.Region)
	if region == "" {
		region = getenv("AWS_REGION")
	}
	if region == "" {
		region = defaultStoreRegion
	}
	config := storage.S3Config{
		Bucket: parsed.Host, Prefix: strings.TrimPrefix(parsed.Path, "/"), Region: region,
		CredentialsSource: storage.CredentialsAmbient, Getenv: getenv,
	}
	if source.Endpoint != nil {
		// An S3-compatible store: path-style addressing, as the managed server's streamer uses.
		config.Endpoint, config.ForcePathStyle = *source.Endpoint, true
		if config.HTTPClient, err = newHTTPClient(tlsconfig.Hop{Name: "object store", TLS: deref(source.Tls), URL: *source.Endpoint, CAFile: caFileFor(deref(source.Tls), options.CAFile)}); err != nil {
			return nil, err
		}
	}
	if keys := source.Credentials; keys != nil {
		accessKey, err := options.ReadSecret(keys.Secret, orDefault(keys.AccessKeyIdKey, defaultAccessKey))
		if err != nil {
			return nil, cannot("The object store's access key could not be read: %v.", err)
		}
		secretKey, err := options.ReadSecret(keys.Secret, orDefault(keys.SecretAccessKeyKey, defaultSecretKey))
		if err != nil {
			return nil, cannot("The object store's secret key could not be read: %v.", err)
		}
		config.CredentialsSource = storage.CredentialsSecret
		config.Getenv = func(name string) string {
			return map[string]string{"AWS_ACCESS_KEY_ID": accessKey, "AWS_SECRET_ACCESS_KEY": secretKey}[name]
		}
	}
	store, err := storage.NewS3Store(ctx, config)
	if err != nil {
		return nil, cannot("The object store could not be used: %v.", err)
	}
	return s3Reader{store: store}, nil
}

func read(ctx context.Context, reader fileReader, result *spec.ModelSizeResult, request spec.ModelSizeRequest, options Options) error {
	where := result.Source.Location
	describe := func(name string, err error) error {
		switch {
		case errors.Is(err, errNotFound):
			return cannot("%s has no %s for %s.", where, name, request.Model)
		case errors.Is(err, errRefused) && request.HfToken == nil && request.Source.Kind != spec.ModelSizeSourceKindObjectStore:
			return cannot("%s refused %s for %s: no such model, or it is gated or private (Hugging Face does not say which). Check the name, or give a Hugging Face token.", where, name, request.Model)
		case errors.Is(err, errRefused):
			return cannot("%s refused %s with the credentials given (a gated model's license may not be accepted).", where, name)
		default:
			return cannot("%s could not be read from %s: %v.", name, where, err)
		}
	}
	configBody, err := readSmall(ctx, reader, "config.json")
	if err != nil {
		return describe("config.json", err)
	}
	config, err := parseConfig(configBody)
	if err != nil {
		return cannot("%s", err)
	}
	files := []string{SingleFile}
	index, err := readSmall(ctx, reader, IndexFile)
	switch {
	case err == nil:
		if files, err = weightFiles(index); err != nil {
			return cannot("%s", err)
		}
	case !errors.Is(err, errNotFound):
		return describe(IndexFile, err)
	}
	totals, err := readHeaders(ctx, reader, files)
	if errors.Is(err, errNotFound) && len(files) == 1 {
		return cannot("%s has no safetensors weights for %s (neither %s nor %s).", where, request.Model, IndexFile, SingleFile)
	}
	if err != nil {
		return describe("the safetensors headers", err)
	}
	fill(result, config, files, totals)
	return nil
}

func readSmall(ctx context.Context, reader fileReader, name string) ([]byte, error) {
	stream, err := reader.open(ctx, name)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	body, err := io.ReadAll(io.LimitReader(stream, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxConfigBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, maxConfigBytes)
	}
	return body, nil
}

// readHeaders reads every file's header, a few at a time.
func readHeaders(ctx context.Context, reader fileReader, files []string) (tensorTotals, error) {
	var (
		group    sync.WaitGroup
		mutex    sync.Mutex
		totals   tensorTotals
		firstErr error
		slots    = make(chan struct{}, headerReads)
	)
	for _, file := range files {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			stream, err := reader.open(ctx, file)
			var one tensorTotals
			if err == nil {
				one, err = readHeader(stream)
				_ = stream.Close()
				if err != nil {
					err = fmt.Errorf("%s: %w", file, err)
				}
			}
			mutex.Lock()
			defer mutex.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			totals.add(one)
		})
	}
	group.Wait()
	return totals, firstErr
}

func fill(result *spec.ModelSizeResult, config modelConfig, files []string, totals tensorTotals) {
	fileBytes := int(totals.fileBytes)
	result.FileBytes = &fileBytes
	if config.tiesEmbeddings() {
		// The files may store the head beside its embedding twin; the server loads one matrix.
		totals = totals.withoutTiedHead()
	}
	weights, parameters := int(totals.bytes), int(totals.parameters)
	result.WeightsBytes, result.Parameters, result.WeightFiles = &weights, &parameters, files
	result.ParametersByDtype = spec.ModelSizeResultParametersByDtype{}
	for dtype, count := range totals.byDtype {
		result.ParametersByDtype[dtype] = int(count)
	}
	if len(config.Architectures) > 0 {
		result.Architecture = &config.Architectures[0]
	}
	if dtype := config.dtype(); dtype != "" {
		result.Dtype = &dtype
	}
	if config.QuantizationConfig != nil && config.QuantizationConfig.QuantMethod != "" {
		result.Quantization = &config.QuantizationConfig.QuantMethod
	}
	if config.MaxPositionEmbeddings > 0 {
		result.MaxContext = &config.MaxPositionEmbeddings
	}
	kv, reason := config.kvCache()
	result.KvCache = kv
	if kv == nil {
		result.KvCacheReason = &reason
	}
}

func deref[T any](value *T) T {
	var zero T
	if value == nil {
		return zero
	}
	return *value
}

func orDefault(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}
