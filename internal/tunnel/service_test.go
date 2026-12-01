package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// newTestService assembles a Service without starting the servers: NewService
// only constructs objects, which is enough to test Handle.
func newTestService() *Service {
	return NewService("127.0.0.1:0", "127.0.0.1:0", nil, 0)
}

func TestHandleRootHealth(t *testing.T) {
	service := newTestService()

	rec := httptest.NewRecorder()
	service.Handle(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Body.String(); got != "Centaur is running" {
		t.Fatalf("body = %q, want %q", got, "Centaur is running")
	}
}

// TestHandleRejectsNonInferenceEndpoints checks that the gateway does not proxy
// Ollama's info/admin endpoints: there is no matching tunnel, so the request must
// not reach the proxy or occupy a tunnel. The model-list endpoints are the
// exception: the gateway answers them itself (TestHandleListModels).
func TestHandleRejectsNonInferenceEndpoints(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
	}{
		{"version", http.MethodGet, "/api/version"},
		{"ps", http.MethodGet, "/api/ps"},
		{"show", http.MethodPost, "/api/show"},
		{"pull", http.MethodPost, "/api/pull"},
		{"push", http.MethodPost, "/api/push"},
		{"create", http.MethodPost, "/api/create"},
		{"copy", http.MethodPost, "/api/copy"},
		{"delete", http.MethodDelete, "/api/delete"},
		{"v1 model", http.MethodGet, "/v1/models/llama3:8b"},
		{"unknown", http.MethodGet, "/unknown"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service := newTestService()

			rec := httptest.NewRecorder()
			service.Handle(rec, httptest.NewRequest(tc.method, tc.target, nil))

			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotImplemented)
			}
		})
	}
}

// TestHandleListModels checks that the model-list endpoints are answered by the
// gateway from the tunnel registry instead of being proxied: the answer is the
// union of the models the connectors advertise, without duplicates, and the
// request does not occupy a tunnel. /api/tags uses the Ollama shape, /v1/models
// the OpenAI one.
func TestHandleListModels(t *testing.T) {
	service := newTestService()
	// Two connectors with an overlapping model list. Register alone is enough to
	// advertise a model: no handshake (Bind) is needed for the list.
	service.registry.Register([]string{"llama3:8b", "nomic"})
	service.registry.Register([]string{"nomic", "gpt-oss:20b"})

	want := []string{"gpt-oss:20b", "llama3:8b", "nomic"}

	t.Run("ollama tags", func(t *testing.T) {
		rec := httptest.NewRecorder()
		service.Handle(rec, httptest.NewRequest(http.MethodGet, "/api/tags", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want %q", got, "application/json")
		}

		var response tagsResponseDto
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
		got := make([]string, 0, len(response.Models))
		for _, model := range response.Models {
			if model.Name != model.Model {
				t.Errorf("tagDto = %+v, want name and model to match", model)
			}
			got = append(got, model.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("models = %v, want %v", got, want)
		}
	})

	t.Run("openai models", func(t *testing.T) {
		rec := httptest.NewRecorder()
		service.Handle(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want %q", got, "application/json")
		}

		var response modelsResponseDto
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
		if response.Object != "list" {
			t.Errorf("object = %q, want %q", response.Object, "list")
		}
		got := make([]string, 0, len(response.Data))
		for _, model := range response.Data {
			if model.Object != "model" {
				t.Errorf("modelDto = %+v, want object %q", model, "model")
			}
			got = append(got, model.Id)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("data = %v, want %v", got, want)
		}
	})

	// The list endpoints never touch the pool: no tunnel is acquired, so the
	// misses counter stays at zero.
	rec := httptest.NewRecorder()
	service.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "centaur_gateway_tunnel_acquire_misses_total 0") {
		t.Errorf("model-list requests occupied a tunnel:\n%s", rec.Body.String())
	}
}

// TestHandleListModelsEmptyRegistry checks that an empty pool answers with empty
// JSON arrays, not null: clients iterate the list unconditionally.
func TestHandleListModelsEmptyRegistry(t *testing.T) {
	service := newTestService()

	tests := []struct {
		name string
		path string
		want string
	}{
		{"ollama tags", "/api/tags", `{"models":[]}`},
		{"openai models", "/v1/models", `{"object":"list","data":[]}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			service.Handle(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestHandleInferenceWithoutTunnel checks that inference endpoints still go to
// the proxy: with no free tunnel we get a 503, not a 501.
func TestHandleInferenceWithoutTunnel(t *testing.T) {
	service := newTestService()

	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"model":"llama3:8b","prompt":"hi"}`)
	service.Handle(rec, httptest.NewRequest(http.MethodPost, "/api/generate", body))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

// TestHandleOpenAIInferenceWithoutTunnel checks that all supported
// OpenAI-compatible inference endpoints reach the proxy: with no free tunnel
// they answer 503, not 501.
func TestHandleOpenAIInferenceWithoutTunnel(t *testing.T) {
	tests := []struct {
		name string
		path string
		body string
	}{
		{"chat completions", "/v1/chat/completions", `{"model":"gpt-oss:20b","messages":[]}`},
		{"completions", "/v1/completions", `{"model":"gpt-oss:20b","prompt":"hi"}`},
		{"embeddings", "/v1/embeddings", `{"model":"nomic","input":"hi"}`},
		{"responses", "/v1/responses", `{"model":"gpt-oss:20b","input":"hi"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service := newTestService()

			rec := httptest.NewRecorder()
			service.Handle(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
			}
		})
	}
}

// TestHandleRecordsMetrics checks that Handle records requests in the gateway
// metrics (endpoint + HTTP status) and that /metrics serves them in the
// Prometheus format.
func TestHandleRecordsMetrics(t *testing.T) {
	service := newTestService()

	// health "/" → 200.
	service.Handle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	// inference with no free tunnel → 503 + the miss is counted.
	service.Handle(httptest.NewRecorder(), httptest.NewRequest(
		http.MethodPost, "/api/generate", strings.NewReader(`{"model":"llama3:8b","prompt":"hi"}`)))
	// a non-inference endpoint → 501 and collapses into endpoint="other".
	service.Handle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/version", nil))

	rec := httptest.NewRecorder()
	service.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want %d", rec.Code, http.StatusOK)
	}

	body := rec.Body.String()
	for _, want := range []string{
		`centaur_gateway_requests_total{code="200",endpoint="/"} 1`,
		`centaur_gateway_requests_total{code="503",endpoint="/api/generate"} 1`,
		`centaur_gateway_requests_total{code="501",endpoint="other"} 1`,
		`centaur_gateway_tunnel_acquire_misses_total 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output does not contain %q\n%s", want, body)
		}
	}
}

// TestHandleInferenceWithDeadTunnel: a dead tunnel never reaches the client.
// Previously such a request went into a closed connection and the client got a
// 502 "tunnel error"; now the tunnel is dropped from the pool and the response is
// a 503, after which the client retries (by then the connector registers new
// tunnels).
func TestHandleInferenceWithDeadTunnel(t *testing.T) {
	service := newTestService()
	registerDeadBound(t, service.registry, "llama3:8b")

	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"model":"llama3:8b","prompt":"hi"}`)
	service.Handle(rec, httptest.NewRequest(http.MethodPost, "/api/generate", body))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if got := rec.Body.String(); !strings.Contains(got, "no free tunnel") {
		t.Fatalf("body = %q, want contain %q", got, "no free tunnel")
	}
}

// TestRoundTripRoutesLargeBody: a body well over the old 1 MiB parse limit is
// still routed by model and reaches the tunnel intact. Before the limit was
// removed such a request got a 503 "no free tunnel": getModel returned an empty
// model and Acquire("") found no tunnel for it.
func TestRoundTripRoutesLargeBody(t *testing.T) {
	const model = "llama3:8b"
	body := `{"images":["` + strings.Repeat("a", 8<<20) + `"],"model":"` + model + `"}`

	registry := NewRegistry(nil)
	id := registry.Register([]string{model})
	conn, clientConn := newTCPConn(t)
	if err := registry.Bind(id, conn); err != nil {
		t.Fatalf("Bind() error = %v", err)
	}

	// The connector side: read the request the gateway writes into the tunnel,
	// check that the body arrived in full, and answer with a short response.
	connectorErr := make(chan error, 1)
	go func() {
		req, err := http.ReadRequest(bufio.NewReader(clientConn))
		if err != nil {
			connectorErr <- fmt.Errorf("read request: %w", err)
			return
		}
		got, err := io.ReadAll(req.Body)
		if err != nil {
			connectorErr <- fmt.Errorf("read request body: %w", err)
			return
		}
		if len(got) != len(body) || string(got) != body {
			connectorErr <- fmt.Errorf("tunnel body length = %d, want %d", len(got), len(body))
			return
		}
		if _, err := io.WriteString(clientConn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"); err != nil {
			connectorErr <- fmt.Errorf("write response: %w", err)
			return
		}
		connectorErr <- nil
	}()

	transport := &tunnelTransport{registry: registry}
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if err := <-connectorErr; err != nil {
		t.Fatal(err)
	}
}

// TestRoundTripTimesOutOnStalledConnector: a connector that reads the request but
// never answers must not block the gateway forever. Before the response idle
// timeout such a request hung until the client's own timeout, and the gateway
// logged the i/o timeout only after the client had already disconnected; now
// RoundTrip fails on its own, so Handle answers 502 while the client is still
// listening.
func TestRoundTripTimesOutOnStalledConnector(t *testing.T) {
	const model = "llama3:8b"

	registry := NewRegistry(nil)
	id := registry.Register([]string{model})
	conn, clientConn := newTCPConn(t)
	if err := registry.Bind(id, conn); err != nil {
		t.Fatalf("Bind() error = %v", err)
	}

	// The connector reads the request in full and then stalls: it never writes a
	// response and never closes the connection. This is an application hang, which
	// TCP keepalive cannot see — the OS keeps ACKing the probes.
	read := make(chan struct{})
	go func() {
		defer close(read)
		req, err := http.ReadRequest(bufio.NewReader(clientConn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
	}()

	const responseTimeout = 50 * time.Millisecond
	transport := &tunnelTransport{registry: registry, responseTimeout: responseTimeout}
	req := httptest.NewRequest(http.MethodPost, "/api/generate", strings.NewReader(`{"model":"`+model+`"}`))

	start := time.Now()
	resp, err := transport.RoundTrip(req)
	elapsed := time.Since(start)

	if err == nil {
		resp.Body.Close()
		t.Fatal("RoundTrip() error = nil, want a read timeout")
	}
	if !strings.Contains(err.Error(), "read response from tunnel") {
		t.Fatalf("RoundTrip() error = %v, want a read-response error", err)
	}
	if elapsed > time.Second {
		t.Fatalf("RoundTrip() took %v, want it to fail within the idle timeout", elapsed)
	}
	<-read
}

// TestHandleStalledConnectorAnswersBadGateway is the end-to-end guarantee of the
// reported bug: when the connector reads the request and then stalls, the client
// must receive a prompt 502 instead of hanging until its own timeout.
func TestHandleStalledConnectorAnswersBadGateway(t *testing.T) {
	const model = "llama3:8b"

	service := newTestService()
	// Shorten the response idle timeout so the test does not wait for the real
	// responseIdleTimeout. The proxy is rebuilt because it captured the old value.
	service.responseTimeout = 50 * time.Millisecond
	service.proxy = newTunnelProxy(service.registry, service.responseTimeout)

	id := service.registry.Register([]string{model})
	conn, clientConn := newTCPConn(t)
	if err := service.registry.Bind(id, conn); err != nil {
		t.Fatalf("Bind() error = %v", err)
	}
	go func() {
		req, err := http.ReadRequest(bufio.NewReader(clientConn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
	}()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/generate", strings.NewReader(`{"model":"`+model+`"}`))

	start := time.Now()
	service.Handle(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadGateway)
	}
	if elapsed > time.Second {
		t.Fatalf("Handle() took %v, want a prompt 502", elapsed)
	}
}

// TestRoundTripIdleTimeoutResetsOnData: the response idle timeout is reset by
// every byte, so a slow but steady stream is not cut short even though its total
// duration reaches the timeout.
func TestRoundTripIdleTimeoutResetsOnData(t *testing.T) {
	const model = "llama3:8b"

	registry := NewRegistry(nil)
	id := registry.Register([]string{model})
	conn, clientConn := newTCPConn(t)
	if err := registry.Bind(id, conn); err != nil {
		t.Fatalf("Bind() error = %v", err)
	}

	go func() {
		req, err := http.ReadRequest(bufio.NewReader(clientConn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		// A chunk every 20ms, well under the 100ms idle timeout, so the total
		// duration reaches the timeout while no single gap does.
		io.WriteString(clientConn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n")
		for range 5 {
			io.WriteString(clientConn, "5\r\nhello\r\n")
			time.Sleep(20 * time.Millisecond)
		}
		io.WriteString(clientConn, "0\r\n\r\n")
	}()

	const responseTimeout = 100 * time.Millisecond
	transport := &tunnelTransport{registry: registry, responseTimeout: responseTimeout}
	req := httptest.NewRequest(http.MethodPost, "/api/generate", strings.NewReader(`{"model":"`+model+`"}`))

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v, want a streamed response", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if want := strings.Repeat("hello", 5); string(body) != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
}

// TestSweepLoopDropsStaleTunnels: the background sweep drops the tunnel of a
// killed connector on its own and terminates when the context is cancelled (which
// is what Stop does).
func TestSweepLoopDropsStaleTunnels(t *testing.T) {
	service := newTestService()
	// The period is shortened: the test should not wait for the real sweepInterval.
	service.sweepEvery = 10 * time.Millisecond
	registerDeadBound(t, service.registry, "llama3:8b")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		service.sweepLoop(ctx)
	}()

	waitEmptyRegistry(t, service.registry, time.Second)

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sweepLoop did not stop on context cancel")
	}
}

// TestNewServiceResponseIdleTimeout checks that NewService honors an explicit
// response idle timeout and falls back to the default otherwise.
func TestNewServiceResponseIdleTimeout(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"explicit", 5 * time.Minute, 5 * time.Minute},
		{"zero falls back to default", 0, responseIdleTimeout},
		{"negative falls back to default", -time.Second, responseIdleTimeout},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service := NewService("127.0.0.1:0", "127.0.0.1:0", nil, tc.in)
			if got := service.responseTimeout; got != tc.want {
				t.Fatalf("responseTimeout = %v, want %v", got, tc.want)
			}
		})
	}
}
