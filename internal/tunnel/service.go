package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/shpak86/centaur/internal/metrics"
)

// requestWriteTimeout limits writing the request into a tunnel: if the connector
// is not reading (a dead tunnel), we do not wait forever.
const requestWriteTimeout = 30 * time.Second

// responseIdleTimeout is the default limit on how long the gateway waits for
// the connector to produce response bytes. It is an idle timeout, not a total
// budget: the read deadline is reset before every read, so a long generation
// that keeps streaming is never cut short, while a connector that never answers
// (or stalls mid-stream) fails the request with 502 instead of leaving the
// client hanging until its own timeout. It is deliberately above the connector's
// default ResponseHeaderTimeout (30s) for the local backend: a healthy connector
// bounds its own wait for the backend's first byte, so only a stuck connector
// reaches this deadline.
//
// It can be overridden with proxy.responseIdleTimeout. When the connector's
// target.responseHeaderTimeout is raised for a slow non-streaming backend, this
// value must be raised above it as well — otherwise the gateway gives up first,
// because a stream:false backend sends no bytes until the whole generation ends.
const responseIdleTimeout = 60 * time.Second

// sweepInterval is the period of the background sweep of dead tunnels from the
// registry. The hot path is protected by the probe in Acquire, so the interval
// affects only the honesty of the pool state metric and the lifetime of dead
// connection descriptors.
const sweepInterval = 5 * time.Second

// errNoTunnel is returned when the pool has no free tunnels.
var errNoTunnel = errors.New("no free tunnel")

// errBadRequestBody is returned when the body of a model endpoint request cannot
// be parsed as JSON: the proxy answers 400 without occupying a tunnel.
var errBadRequestBody = errors.New("bad request body")

// Service is the gateway side of the tunnel pool: it serves the tunnel
// registration API, accepts tunnel connections, and proxies client requests to
// them.
type Service struct {
	apiServer    *ApiServer
	tunnelServer *TunnelServer
	registry     *Registry
	proxy        *httputil.ReverseProxy
	metrics      *metrics.Metrics
	ctx          context.Context
	cancel       context.CancelFunc
	// sweepEvery is the dead-tunnel sweep period; it equals sweepInterval in
	// normal operation and is shortened in tests.
	sweepEvery time.Duration
	// responseTimeout is the idle deadline for reading a tunnel response; it
	// equals responseIdleTimeout in normal operation and is shortened in tests.
	responseTimeout time.Duration
}

// NewService creates a tunnel-pool service listening on apiAddr (the
// registration HTTP API) and tunnelAddr (the TCP pool). apiKeys is the list of
// accepted connector API keys.
//
// responseIdle is the idle deadline for reading a tunnel response (see
// proxy.responseIdleTimeout). A value <= 0 falls back to responseIdleTimeout.
func NewService(apiAddr, tunnelAddr string, apiKeys []string, responseIdle time.Duration) *Service {
	httpOps := httpServerOps{
		Address:           apiAddr,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	tunnelOps := tunnelServerOps{
		Address:           tunnelAddr,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if responseIdle <= 0 {
		responseIdle = responseIdleTimeout
	}
	service := Service{sweepEvery: sweepInterval, responseTimeout: responseIdle}
	service.ctx, service.cancel = context.WithCancel(context.Background())
	service.metrics = metrics.New()
	service.registry = NewRegistry(service.metrics)
	authManager := NewAuthManager(apiKeys)
	service.apiServer = NewApiServer(httpOps, authManager, service.registry)
	service.tunnelServer = NewTunnelServer(tunnelOps, service.registry)
	service.proxy = newTunnelProxy(service.registry, service.responseTimeout)
	return &service
}

// newTunnelProxy builds the reverse proxy that sends a request into a tunnel.
// httputil.ReverseProxy parses the incoming request and re-serializes it itself
// (streaming the body), so neither hijacking the client connection nor manual
// HTTP parsing is needed.
func newTunnelProxy(registry *Registry, responseTimeout time.Duration) *httputil.ReverseProxy {
	// The address is fictitious: the transport always dials the tunnel socket
	// anyway, but ReverseProxy requires an absolute URL.
	target := &url.URL{Scheme: "http", Host: "tunnel"}

	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
		},

		// For Ollama's NDJSON streaming: flush every chunk immediately.
		FlushInterval: -1,

		Transport: &tunnelTransport{registry: registry, responseTimeout: responseTimeout},

		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errNoTunnel) {
				slog.Debug("No free tunnel for request", "path", r.URL.Path)
				http.Error(w, "no free tunnel", http.StatusServiceUnavailable)
				return
			}
			if errors.Is(err, errBadRequestBody) {
				slog.Debug("Bad request body", "path", r.URL.Path, "error", err)
				http.Error(w, "bad request body", http.StatusBadRequest)
				return
			}
			slog.Error("Proxy request", "error", err)
			http.Error(w, "tunnel error", http.StatusBadGateway)
		},
	}
}

// tunnelTransport sends each request into a separate tunnel.
// Tunnels are single-use: after the response the connection is closed and the
// connector registers a new tunnel — so reconnection does not depend on what
// happens to the client connection.
type tunnelTransport struct {
	registry *Registry
	// responseTimeout is the idle deadline for reading the response: the read
	// deadline is reset before every read (see idleReader). Zero disables it.
	responseTimeout time.Duration
}

// idleReader resets the read deadline before every read from the tunnel, so
// responseTimeout applies to the whole response — headers and body — as an idle
// timeout: every byte that arrives resets it. A long stream that keeps producing
// data is therefore never cut short, while a stalled connector fails the read
// instead of blocking the gateway (and thus the client) indefinitely.
type idleReader struct {
	conn    net.Conn
	timeout time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	if err := r.conn.SetReadDeadline(time.Now().Add(r.timeout)); err != nil {
		return 0, err
	}
	return r.conn.Read(p)
}

func (t *tunnelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The model name is needed for routing, so the body is read before Acquire:
	// a broken body yields 400 without occupying a tunnel. getModel puts the
	// body back into req.Body — req.Write writes it below.
	model, err := getModel(req)
	if err != nil {
		return nil, err
	}

	// Tunnels are single-use: if no matching tunnel is free right now, return
	// errNoTunnel (503) immediately — whether to retry is up to the client.
	tunnel, exists := t.registry.Acquire(model)
	if !exists {
		return nil, errNoTunnel
	}

	// The client may have disconnected while we wait for the response: close the
	// tunnel to unblock the read instead of waiting for the idle timeout. The
	// tunnel is single-use, so closing it is what we would do anyway.
	stopWatch := context.AfterFunc(req.Context(), func() {
		tunnel.Close()
	})
	defer stopWatch()

	// Ask the connector to close the tunnel after the response (Connection:
	// close): the tunnel stays single-use and does not linger waiting for the
	// next request.
	req.Close = true

	tunnel.Conn.SetWriteDeadline(time.Now().Add(requestWriteTimeout))
	err = req.Write(tunnel.Conn)
	tunnel.Conn.SetWriteDeadline(time.Time{})
	if err != nil {
		tunnel.Close()
		return nil, fmt.Errorf("write request to tunnel: %w", err)
	}
	slog.Info(
		"tunnel request sent",
		"token", tunnel.Id,
		"remote", tunnel.Conn.RemoteAddr().String(),
		"method", req.Method,
		"path", req.URL.Path,
		"model", model,
	)

	// Reading the response is bounded by an idle timeout: a long generation that
	// keeps streaming is not cut short, but a connector that stops answering
	// fails here with 502 (see responseIdleTimeout) instead of hanging the client.
	var reader io.Reader = tunnel.Conn
	if t.responseTimeout > 0 {
		reader = idleReader{conn: tunnel.Conn, timeout: t.responseTimeout}
	}
	resp, err := http.ReadResponse(bufio.NewReader(reader), req)
	if err != nil {
		tunnel.Close()
		return nil, fmt.Errorf("read response from tunnel: %w", err)
	}
	slog.Info("tunnel response received",
		"token", tunnel.Id,
		"remote", tunnel.Conn.RemoteAddr().String(),
		"status", resp.Status)

	// Release the tunnel together with the response body: by then it is read.
	resp.Body = &tunnelBody{ReadCloser: resp.Body, tunnel: tunnel, registry: t.registry}

	return resp, nil
}

// tunnelBody closes the single-use tunnel once the response body is fully read.
type tunnelBody struct {
	io.ReadCloser
	once     sync.Once
	tunnel   *Tunnel
	registry *Registry
}

func (b *tunnelBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		b.tunnel.Close()
	})
	return err
}

// ListenAndServe starts the tunnel API and TCP servers and blocks until both
// stop.
func (s *Service) ListenAndServe() error {
	// The sweeper runs in its own goroutine rather than in the shared WaitGroup:
	// it exits on context cancellation (Stop or the defer below), and wg.Wait()
	// would otherwise wait for it forever.
	defer s.cancel()
	go s.sweepLoop(s.ctx)

	wg := sync.WaitGroup{}
	wg.Go(func() {
		err := s.apiServer.ListenAndServe()
		if err != nil {
			slog.Error("Tunnel API server", "error", err)
		}
	})
	wg.Go(func() {
		err := s.tunnelServer.ListenAndServe()
		if err != nil {
			slog.Error("Tunnel server", "error", err)
		}
	})
	wg.Wait()
	return nil
}

// sweepLoop periodically removes dead tunnels from the registry: otherwise a
// dead connector's tunnel stays "ready" in the pool and is handed to a client.
func (s *Service) sweepLoop(ctx context.Context) {
	ticker := time.NewTicker(s.sweepEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if dropped := s.registry.Sweep(); dropped > 0 {
				slog.Info("Sweep stale tunnels", "dropped", dropped)
			}
		}
	}
}

// Stop gracefully shuts down the tunnel API and TCP servers.
func (s *Service) Stop(ctx context.Context) error {
	// The sweeper first, then the servers: otherwise it would touch the registry
	// during shutdown.
	s.cancel()

	errs := make([]error, 0, 2)
	if err := s.apiServer.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop api server: %w", err))
	}
	if err := s.tunnelServer.Stop(); err != nil {
		errs = append(errs, fmt.Errorf("stop tunnel server: %w", err))
	}
	return errors.Join(errs...)
}

// MetricsHandler returns the gateway metrics in the Prometheus text format.
// It is served by a separate MetricsServer on metrics.address (GET /metrics),
// not by the client proxy on proxy.address.
func (s *Service) MetricsHandler() http.Handler {
	return s.metrics.Handler()
}

// Handle serves a client request on the gateway's proxy address.
//
// Inference endpoints (modelPaths) are proxied into a free tunnel: the gateway
// performs inference rather than managing a remote Ollama, so other info/admin
// endpoints (version, ps, show, pull, push, create, copy, delete,
// /v1/models/{model}) are not proxied and answer 501 instead.
//
// Three paths are answered by the gateway itself, without occupying a tunnel:
// GET / (the liveness check, which Ollama clients ping) and the model-list
// endpoints GET /api/tags and GET /v1/models.
func (s *Service) Handle(w http.ResponseWriter, r *http.Request) {
	endpoint := endpointLabel(r.URL.Path)
	rec := &statusRecorder{ResponseWriter: w}
	start := time.Now()
	defer func() {
		s.metrics.RequestsTotal.WithLabelValues(endpoint, strconv.Itoa(rec.statusCode())).Inc()
		s.metrics.RequestDuration.WithLabelValues(endpoint).Observe(time.Since(start).Seconds())
	}()

	// GET / is the gateway liveness check: Ollama clients ping the root.
	// Answer it ourselves without going into a tunnel.
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		rec.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if _, err := rec.Write([]byte("Centaur is running")); err != nil {
			slog.Debug("Write health response", "error", err)
		}
		return
	}

	// Model-list endpoints are answered by the gateway, not proxied: the list is
	// the union of the models the connected connectors announce (target.models),
	// so it does not depend on which of them holds which model, and the request
	// does not occupy a tunnel. Ollama clients call GET /api/tags, OpenAI clients
	// call GET /v1/models; the shape differs, the source is the same registry.
	if r.Method == http.MethodGet && (r.URL.Path == "/api/tags" || r.URL.Path == "/v1/models") {
		s.writeModelList(rec, r.URL.Path)
		return
	}

	if _, ok := modelPaths[r.URL.Path]; !ok {
		slog.Debug("Rejected non-inference request", "method", r.Method, "path", r.URL.Path)
		http.Error(rec, "centaur gateway proxies inference endpoints only", http.StatusNotImplemented)
		return
	}

	s.proxy.ServeHTTP(rec, r)
}

// writeModelList answers a model-list endpoint from the tunnel registry.
//
// The list is what the connected connectors advertise (target.models) rather than
// what their backends have loaded: a model is listed while at least one tunnel
// that announced it is registered, including a pending one whose handshake has
// not completed, and it is dropped only when the background sweep removes the
// last such tunnel. Models are de-duplicated and the order is not defined.
//
// path is either /api/tags (the Ollama shape) or /v1/models (the OpenAI one).
func (s *Service) writeModelList(w http.ResponseWriter, path string) {
	models := s.registry.Models()

	// The slices are allocated even when empty: both clients expect a JSON array,
	// not null.
	var payload any
	if path == "/api/tags" {
		response := tagsResponseDto{Models: make([]tagDto, 0, len(models))}
		for _, model := range models {
			response.Models = append(response.Models, tagDto{Name: model, Model: model})
		}
		payload = response
	} else {
		response := modelsResponseDto{Object: "list", Data: make([]modelDto, 0, len(models))}
		for _, model := range models {
			response.Data = append(response.Data, modelDto{Id: model, Object: "model"})
		}
		payload = response
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("Write model list response", "path", path, "error", err)
	}
	slog.Debug("Write model list response", "path", path, "models", models)

}

// endpointLabel bounds metric cardinality: inference endpoints use their own
// path, the root is used as is, and everything else collapses into "other".
func endpointLabel(path string) string {
	if path == "/" {
		return path
	}
	if _, ok := modelPaths[path]; ok {
		return path
	}
	return "other"
}

// statusRecorder records the HTTP response status for metrics. It implements
// http.Flusher and Unwrap: without them the wrapper would break NDJSON
// streaming, which ReverseProxy flushes via http.NewResponseController.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *statusRecorder) statusCode() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}
