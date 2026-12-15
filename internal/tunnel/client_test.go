package tunnel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// testToken is a 16-byte token, like rand.Text()[:16] in the gateway registry:
// the tunnel server reads exactly 16 handshake bytes.
const testToken = "0123456789abcdef"

// testTimeout limits how long client tests wait for events.
const testTimeout = 5 * time.Second

// syncBuffer is a concurrency-safe io.Writer for capturing log output: the
// proxy writes from the served request's goroutine while the test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newRegisterServer starts a fake pool HTTP API: it answers a tunnel
// registration with a token and checks the ApiKey to catch a regression in the
// header.
func newRegisterServer(t *testing.T, apiKey string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tunnels/register" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("ApiKey") != apiKey {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(registerTunnelResponse{Token: testToken}); err != nil {
			t.Errorf("encode register response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newTunnelPool starts a fake pool TCP server: it accepts connections, reads the
// 16-byte handshake and passes the connection to handler.
func newTunnelPool(t *testing.T, handler func(conn net.Conn)) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tunnel pool: %v", err)
	}
	t.Cleanup(func() { listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				handshake := make([]byte, len(testToken))
				if _, err := io.ReadFull(conn, handshake); err != nil {
					conn.Close()
					return
				}
				handler(conn)
			}(conn)
		}
	}()

	return listener.Addr().String()
}

// startClient runs Serve in a goroutine and guarantees the client is stopped when
// the test finishes.
func startClient(t *testing.T, client *Client) {
	t.Helper()

	served := make(chan struct{})
	go func() {
		defer close(served)
		client.Serve()
	}()

	t.Cleanup(func() {
		client.Close()
		select {
		case <-served:
		case <-time.After(testTimeout):
			t.Error("Serve() did not stop after Close()")
		}
	})
}

// TestServeHoldsConfiguredTunnels checks that the connector holds exactly as many
// tunnels as pool.tunnels specifies: each worker registers its own tunnel and
// keeps it open waiting for a request.
func TestServeHoldsConfiguredTunnels(t *testing.T) {
	const tunnels = 3
	const apiKey = "key"

	register := newRegisterServer(t, apiKey)
	opened := make(chan net.Conn, tunnels)

	held := make([]net.Conn, 0, tunnels)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) {
		// The tunnel stays open: the connector must keep it ready until the
		// gateway hands it a request.
		opened <- conn
	})

	client := NewClient(register.URL, tunnelAddr, "http://127.0.0.1:1", apiKey, []string{"m"}, tunnels, 0)
	startClient(t, client)

	seen := make(map[net.Conn]struct{}, tunnels)
	for len(seen) < tunnels {
		select {
		case conn := <-opened:
			if _, dup := seen[conn]; dup {
				t.Fatal("same tunnel connection opened twice")
			}
			seen[conn] = struct{}{}
			held = append(held, conn)
		case <-time.After(testTimeout):
			t.Fatalf("%d tunnels opened concurrently, want %d", len(seen), tunnels)
		}
	}

	t.Cleanup(func() {
		for _, conn := range held {
			conn.Close()
		}
	})
}

// TestServeProxiesTunnelRequestToOllama checks the end-to-end path of a single
// tunnel: the client registers, brings up a connection and proxies the request
// arriving over it to Ollama, returning the response back.
func TestServeProxiesTunnelRequestToOllama(t *testing.T) {
	const apiKey = "key"

	targetPath := make(chan string, 1)
	targetBody := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read ollama request body: %v", err)
		}
		select {
		case targetPath <- r.URL.Path:
		default:
		}
		select {
		case targetBody <- string(body):
		default:
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("pong")); err != nil {
			t.Errorf("write ollama response: %v", err)
		}
	}))
	t.Cleanup(target.Close)

	register := newRegisterServer(t, apiKey)

	type tunnelResult struct {
		status int
		body   string
	}
	result := make(chan tunnelResult, 1)

	// newTunnelPool plays the gateway: it writes one request into the tunnel and
	// reads the response, just like tunnelTransport.RoundTrip does.
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) {
		req, err := http.NewRequest(http.MethodPost, "http://tunnel/api/generate", strings.NewReader(`{"model":"m"}`))
		if err != nil {
			t.Errorf("build tunnel request: %v", err)
			return
		}
		req.Close = true
		if err := req.Write(conn); err != nil {
			t.Errorf("write request to tunnel: %v", err)
			return
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Errorf("read response from tunnel: %v", err)
			return
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Errorf("read tunnel response body: %v", err)
			return
		}
		select {
		case result <- tunnelResult{status: resp.StatusCode, body: string(body)}:
		default:
		}
	})

	client := NewClient(register.URL, tunnelAddr, target.URL, apiKey, []string{"m"}, 1, 0)
	startClient(t, client)

	select {
	case got := <-result:
		if got.status != http.StatusOK {
			t.Fatalf("tunnel response status = %d, want %d", got.status, http.StatusOK)
		}
		if got.body != "pong" {
			t.Fatalf("tunnel response body = %q, want %q", got.body, "pong")
		}
	case <-time.After(testTimeout):
		t.Fatal("no request was proxied through the tunnel")
	}

	select {
	case path := <-targetPath:
		if path != "/api/generate" {
			t.Fatalf("ollama path = %q, want %q", path, "/api/generate")
		}
	case <-time.After(testTimeout):
		t.Fatal("ollama did not receive the request")
	}

	select {
	case body := <-targetBody:
		if body != `{"model":"m"}` {
			t.Fatalf("ollama body = %q, want %q", body, `{"model":"m"}`)
		}
	case <-time.After(testTimeout):
		t.Fatal("ollama body was not received")
	}
}

// TestServeLogsProxiedRequests checks that the connector logs what it proxies:
// a line when the request arrives and a line with the backend's status when the
// response comes back, so the connector's log shows its proxying activity.
func TestServeLogsProxiedRequests(t *testing.T) {
	const apiKey = "key"

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("pong")); err != nil {
			t.Errorf("write ollama response: %v", err)
		}
	}))
	t.Cleanup(target.Close)

	// The proxy logs through the process-wide logger; capture it and restore the
	// previous one when the test ends.
	var logs syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	register := newRegisterServer(t, apiKey)

	result := make(chan int, 1)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) {
		req, err := http.NewRequest(http.MethodPost, "http://tunnel/api/generate", strings.NewReader(`{"model":"m"}`))
		if err != nil {
			t.Errorf("build tunnel request: %v", err)
			return
		}
		req.Close = true
		if err := req.Write(conn); err != nil {
			t.Errorf("write request to tunnel: %v", err)
			return
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Errorf("read response from tunnel: %v", err)
			return
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Errorf("read tunnel response body: %v", err)
			return
		}
		select {
		case result <- resp.StatusCode:
		default:
		}
	})

	client := NewClient(register.URL, tunnelAddr, target.URL, apiKey, []string{"m"}, 1, 0)
	startClient(t, client)

	select {
	case status := <-result:
		if status != http.StatusOK {
			t.Fatalf("tunnel response status = %d, want %d", status, http.StatusOK)
		}
	case <-time.After(testTimeout):
		t.Fatal("no request was proxied through the tunnel")
	}

	// The proxy logs both lines from the goroutine serving the request, i.e.
	// before the response reaches the tunnel, so they are already written here.
	output := logs.String()
	for _, want := range []string{"proxy request", "proxy response", "path=/api/generate", "status=200"} {
		if !strings.Contains(output, want) {
			t.Fatalf("proxied request was not logged: log output %q does not contain %q", output, want)
		}
	}
}

// TestServeProxiesOpenAIRequest checks that an OpenAI-compatible request keeps
// its path, query, Authorization header, and body when proxied to the local
// backend.
func TestServeProxiesOpenAIRequest(t *testing.T) {
	const apiKey = "key"
	const requestBody = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`

	type captured struct {
		path  string
		query string
		auth  string
		body  string
	}
	targetReq := make(chan captured, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read target request body: %v", err)
		}
		select {
		case targetReq <- captured{
			path:  r.URL.Path,
			query: r.URL.RawQuery,
			auth:  r.Header.Get("Authorization"),
			body:  string(body),
		}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"id":"chatcmpl-1"}`)); err != nil {
			t.Errorf("write target response: %v", err)
		}
	}))
	t.Cleanup(target.Close)

	register := newRegisterServer(t, apiKey)

	result := make(chan int, 1)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) {
		req, err := http.NewRequest(http.MethodPost, "http://tunnel/v1/chat/completions?trace=1", strings.NewReader(requestBody))
		if err != nil {
			t.Errorf("build tunnel request: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		req.Close = true
		if err := req.Write(conn); err != nil {
			t.Errorf("write request to tunnel: %v", err)
			return
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Errorf("read response from tunnel: %v", err)
			return
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Errorf("read tunnel response body: %v", err)
			return
		}
		select {
		case result <- resp.StatusCode:
		default:
		}
	})

	client := NewClient(register.URL, tunnelAddr, target.URL, apiKey, []string{"m"}, 1, 0)
	startClient(t, client)

	select {
	case status := <-result:
		if status != http.StatusOK {
			t.Fatalf("tunnel response status = %d, want %d", status, http.StatusOK)
		}
	case <-time.After(testTimeout):
		t.Fatal("no request was proxied through the tunnel")
	}

	select {
	case got := <-targetReq:
		if got.path != "/v1/chat/completions" {
			t.Fatalf("target path = %q, want %q", got.path, "/v1/chat/completions")
		}
		if got.query != "trace=1" {
			t.Fatalf("target query = %q, want %q", got.query, "trace=1")
		}
		if got.auth != "Bearer client-key" {
			t.Fatalf("target Authorization = %q, want %q", got.auth, "Bearer client-key")
		}
		if got.body != requestBody {
			t.Fatalf("target body = %q, want %q", got.body, requestBody)
		}
	case <-time.After(testTimeout):
		t.Fatal("target did not receive the request")
	}
}

// TestNewClientResponseHeaderTimeout checks that NewClient honors an explicit
// backend response-header timeout and falls back to the default otherwise.
func TestNewClientResponseHeaderTimeout(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"explicit", 5 * time.Minute, 5 * time.Minute},
		{"zero falls back to default", 0, defaultResponseHeaderTimeout},
		{"negative falls back to default", -time.Second, defaultResponseHeaderTimeout},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("http://127.0.0.1:1", "127.0.0.1:2", "http://127.0.0.1:3", "k", []string{"m"}, 1, tc.in)
			if got := client.transport.ResponseHeaderTimeout; got != tc.want {
				t.Fatalf("ResponseHeaderTimeout = %v, want %v", got, tc.want)
			}
		})
	}
}
