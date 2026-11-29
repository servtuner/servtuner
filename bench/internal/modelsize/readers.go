package modelsize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/smithy-go"

	"github.com/servtuner/servtuner/bench/internal/storage"
	"github.com/servtuner/servtuner/bench/internal/tlsconfig"
)

var (
	// errNotFound: the source has no such file.
	errNotFound = errors.New("not found")
	// errRefused: the source refused the request (401 or 403, or S3 access denied).
	errRefused = errors.New("refused")
)

// HubEndpoint is Hugging Face, where a hub source reads from.
const HubEndpoint = "https://huggingface.co"

// requestTimeout bounds one file read: config.json and the index are small,
// and a safetensors header is read without the tensors after it.
const requestTimeout = 2 * time.Minute

// maxRedirects bounds Hugging Face's resolve redirects (to its CDN, then
// possibly a signed storage URL).
const maxRedirects = 10

// fileReader opens one of the model's files by its name in the repository.
// The caller reads what it needs and closes the stream.
type fileReader interface {
	open(ctx context.Context, name string) (io.ReadCloser, error)
}

// httpReader reads a Hugging Face repository, or a mirror that serves the same
// /<model>/resolve/<revision>/<file> paths.
type httpReader struct {
	client   *http.Client
	endpoint string
	model    string
	revision string
	token    string
}

// newHTTPClient trusts the system pool (which honours SSL_CERT_FILE) plus
// caFile, and follows redirects only to https: Hugging Face answers resolve
// with a redirect to its CDN. Go drops the Authorization header when a
// redirect leaves the host, so the token never reaches the CDN.
func newHTTPClient(hop tlsconfig.Hop) (*http.Client, error) {
	tlsConfig, err := tlsconfig.ClientConfig(hop)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("more than %d redirects", maxRedirects)
			}
			if via[0].URL.Scheme == "https" && request.URL.Scheme != "https" {
				return fmt.Errorf("refused a redirect from https to %s", request.URL.Redacted())
			}
			return nil
		},
	}, nil
}

func (r httpReader) open(ctx context.Context, name string) (io.ReadCloser, error) {
	location := fmt.Sprintf("%s/%s/resolve/%s/%s", strings.TrimSuffix(r.endpoint, "/"), r.model, url.PathEscape(r.revision), name)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	if r.token != "" {
		request.Header.Set("Authorization", "Bearer "+r.token)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, err
	}
	switch {
	case response.StatusCode == http.StatusOK || response.StatusCode == http.StatusPartialContent:
		return response.Body, nil
	case response.StatusCode == http.StatusNotFound:
		err = errNotFound
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		err = errRefused
	default:
		err = fmt.Errorf("HTTP %d", response.StatusCode)
	}
	_ = response.Body.Close()
	return nil, err
}

// s3Reader reads the model's files under an S3 prefix.
type s3Reader struct {
	store *storage.S3Store
}

func (r s3Reader) open(ctx context.Context, name string) (io.ReadCloser, error) {
	body, err := r.store.Get(ctx, name)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, errNotFound
	}
	var apiError smithy.APIError
	if errors.As(err, &apiError) && (apiError.ErrorCode() == "AccessDenied" || apiError.ErrorCode() == "Forbidden") {
		return nil, errRefused
	}
	return body, err
}
