package pipeline

import (
	"errors"
	"net/http"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
	"github.com/servtuner/servtuner/bench/internal/tlsconfig"
)

// kvOffloadEndpoint is the KV offload layer's frontend as a hop of its own: its
// own tls and its own key, the same for a run's snapshot, a boot probe and
// check-target. err is a hop that cannot be built (tls against the URL's
// scheme, unusable settings), which fails a run at resolve. unavailable is a
// Secret that is not there, the hop's certificate files or the frontend's key:
// the endpoint still comes back, failing every request or asking without the
// key, and the caller says so.
func (s secrets) kvOffloadEndpoint(offload *spec.KvOffload, timeout time.Duration) (endpoint target.Endpoint, unavailable, err error) {
	hop, err := s.hop("target.kv_offload", offload.Tls, offload.Endpoint)
	var client *http.Client
	switch {
	case errors.Is(err, errSecretUnavailable):
		unavailable = err
		client = &http.Client{Transport: unavailableTransport{err: err}}
	case err != nil:
		return target.Endpoint{}, nil, err
	default:
		if client, err = tlsconfig.NewHTTPClient(hop, timeout); err != nil {
			return target.Endpoint{}, nil, err
		}
	}
	authorization, err := s.kvOffloadAuthorization(offload)
	switch {
	case errors.Is(err, errSecretUnavailable):
		unavailable = errors.Join(unavailable, err)
	case err != nil:
		return target.Endpoint{}, nil, err
	}
	return target.Endpoint{Client: client, BaseURL: offload.Endpoint, Authorization: authorization}, unavailable, nil
}
