package connector

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testToken is a 16-byte token, like rand.Text()[:16] in the gateway registry:
// the fake tunnel server reads exactly 16 handshake bytes.
const testToken = "0123456789abcdef"

// testTimeout limits how long tests wait for runtime events.
const testTimeout = 5 * time.Second

// newRegisterServer starts a fake pool HTTP API: it checks the ApiKey, records
// the advertised models of every registration on the returned channel, and
// answers with a token.
func newRegisterServer(t *testing.T, apiKey string) (*httptest.Server, chan []string) {
	t.Helper()

	registrations := make(chan []string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tunnels/register" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("ApiKey") != apiKey {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		var request struct {
			Models []string `json:"models"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode register request: %v", err)
		}
		select {
		case registrations <- request.Models:
		default:
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"token": testToken}); err != nil {
			t.Errorf("encode register response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, registrations
}

// newTunnelPool starts a fake pool TCP server: it reads the 16-byte handshake
// and passes the connection to handler. It returns the listen address.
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

// configForGateway builds a valid connector configuration that points pool at
// the fake register API and TCP pool, so a real tunnel client can start.
func configForGateway(t *testing.T, registerURL, tunnelAddr string) Configuration {
	t.Helper()

	api, err := url.Parse(registerURL)
	if err != nil {
		t.Fatalf("parse register URL %q: %v", registerURL, err)
	}
	host, apiPortText, err := net.SplitHostPort(api.Host)
	if err != nil {
		t.Fatalf("split register host %q: %v", api.Host, err)
	}
	apiPort, err := strconv.Atoi(apiPortText)
	if err != nil {
		t.Fatalf("parse register port %q: %v", apiPortText, err)
	}
	_, tunnelPortText, err := net.SplitHostPort(tunnelAddr)
	if err != nil {
		t.Fatalf("split tunnel address %q: %v", tunnelAddr, err)
	}
	tunnelPort, err := strconv.Atoi(tunnelPortText)
	if err != nil {
		t.Fatalf("parse tunnel port %q: %v", tunnelPortText, err)
	}

	config := validConfig()
	config.Pool.Address = host
	config.Pool.ApiPort = apiPort
	config.Pool.TunnelPort = tunnelPort
	config.Pool.ApiKey = "key"
	config.Pool.Tunnels = 1
	config.Target.Models = []string{"m"}
	return config
}

// waitRegistration waits for the next registration and checks its models.
func waitRegistration(t *testing.T, registrations <-chan []string, want []string) {
	t.Helper()

	select {
	case got := <-registrations:
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("registered models = %v, want %v", got, want)
		}
	case <-time.After(testTimeout):
		t.Fatalf("no registration with models %v", want)
	}
}

func TestManagerStartStop(t *testing.T) {
	register, registrations := newRegisterServer(t, "key")
	opened := make(chan net.Conn, 1)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) { opened <- conn })

	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), "", "127.0.0.1:18184")

	if status := manager.Status(); status.Running {
		t.Fatal("Status().Running = true before Start")
	}

	if err := manager.Start(); err != nil {
		t.Fatalf("Start() = %v, want nil", err)
	}
	t.Cleanup(func() { manager.Stop() })

	status := manager.Status()
	if !status.Running {
		t.Fatal("Status().Running = false after Start")
	}
	if status.LastError != "" {
		t.Fatalf("Status().LastError = %q, want empty", status.LastError)
	}

	waitRegistration(t, registrations, []string{"m"})

	select {
	case conn := <-opened:
		t.Cleanup(func() { conn.Close() })
	case <-time.After(testTimeout):
		t.Fatal("connector did not open a tunnel")
	}

	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop() = %v, want nil", err)
	}
	if status := manager.Status(); status.Running {
		t.Fatal("Status().Running = true after Stop")
	}
	// Stopping an already stopped connector is a no-op.
	if err := manager.Stop(); err != nil {
		t.Fatalf("second Stop() = %v, want nil", err)
	}
}

func TestManagerStartTwice(t *testing.T) {
	register, _ := newRegisterServer(t, "key")
	opened := make(chan net.Conn, 2)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) { opened <- conn })

	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), "", "127.0.0.1:18184")
	if err := manager.Start(); err != nil {
		t.Fatalf("Start() = %v, want nil", err)
	}
	t.Cleanup(func() {
		manager.Stop()
		for len(opened) > 0 {
			(<-opened).Close()
		}
	})

	if err := manager.Start(); err == nil {
		t.Fatal("second Start() = nil, want an error")
	}
}

func TestManagerStartInvalidConfig(t *testing.T) {
	manager := NewManager(Configuration{}, "", "127.0.0.1:18184")

	if err := manager.Start(); err == nil {
		t.Fatal("Start() = nil, want a validation error")
	}

	status := manager.Status()
	if status.Running {
		t.Fatal("Status().Running = true after a failed Start")
	}
	if status.LastError == "" {
		t.Fatal("Status().LastError is empty after a failed Start")
	}
}

func TestManagerStartRejectsAddressWithPort(t *testing.T) {
	// The Gateway's own pool.address is host:port. Pasting it into the
	// connector's pool.address used to slip past validation and fail much
	// later with a cryptic client error such as
	// `parse "http://127.0.0.1:18181:18182": invalid port ":18181:18182"`
	// (and an endless retry loop). Start must refuse it up front.
	config := validConfig()
	config.Pool.Address = "127.0.0.1:18181"

	manager := NewManager(config, "", "127.0.0.1:18184")
	t.Cleanup(func() { manager.Stop() })

	err := manager.Start()
	if err == nil {
		t.Fatal("Start() = nil, want a validation error for a pool.address with a port")
	}
	if !strings.Contains(err.Error(), "without a port") {
		t.Fatalf("Start() = %v, want it to explain that the host must not carry a port", err)
	}

	status := manager.Status()
	if status.Running {
		t.Fatal("Status().Running = true after a failed Start")
	}
	if status.LastError == "" {
		t.Fatal("Status().LastError is empty after a failed Start")
	}
}

func TestManagerRestartAppliesConfig(t *testing.T) {
	register, registrations := newRegisterServer(t, "key")
	opened := make(chan net.Conn, 4)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) { opened <- conn })

	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), "", "127.0.0.1:18184")
	if err := manager.Start(); err != nil {
		t.Fatalf("Start() = %v, want nil", err)
	}
	t.Cleanup(func() {
		manager.Stop()
		for len(opened) > 0 {
			(<-opened).Close()
		}
	})
	waitRegistration(t, registrations, []string{"m"})

	updated := manager.Config()
	updated.Target.Models = []string{"m2"}
	manager.UpdateConfig(updated)
	if status := manager.Status(); !status.ConfigDirty {
		t.Fatal("Status().ConfigDirty = false after UpdateConfig")
	}

	if err := manager.Restart(); err != nil {
		t.Fatalf("Restart() = %v, want nil", err)
	}

	// The restarted client must register the new models: that proves Restart
	// applied the updated configuration rather than reusing the old one.
	waitRegistration(t, registrations, []string{"m2"})

	status := manager.Status()
	if !status.Running {
		t.Fatal("Status().Running = false after Restart")
	}
	// Restart applies the configuration in memory only: the file is written by a
	// save, which is what the console's Start does after starting the client.
	if !status.ConfigDirty {
		t.Fatal("Status().ConfigDirty = false after Restart, want true until the file is written")
	}
}

func TestManagerUpdateConfigAppliesDefaultPorts(t *testing.T) {
	manager := NewManager(Configuration{}, "", "127.0.0.1:18184")

	// An empty port field in the console posts 0: the manager fills in the
	// gateway defaults so the user does not have to type them.
	manager.UpdateConfig(Configuration{Pool: PoolConfiguration{Address: "gateway.lan"}})

	config := manager.Config()
	if config.Pool.TunnelPort != defaultTunnelPort {
		t.Fatalf("pool.tunnelPort = %d, want the default %d", config.Pool.TunnelPort, defaultTunnelPort)
	}
	if config.Pool.ApiPort != defaultApiPort {
		t.Fatalf("pool.apiPort = %d, want the default %d", config.Pool.ApiPort, defaultApiPort)
	}

	// Explicit ports always win over the defaults.
	manager.UpdateConfig(Configuration{Pool: PoolConfiguration{Address: "gateway.lan", TunnelPort: 19000, ApiPort: 19001}})
	config = manager.Config()
	if config.Pool.TunnelPort != 19000 || config.Pool.ApiPort != 19001 {
		t.Fatalf("pool ports = %d/%d, want 19000/19001", config.Pool.TunnelPort, config.Pool.ApiPort)
	}
}

func TestManagerConfigIsACopy(t *testing.T) {
	manager := NewManager(validConfig(), "", "127.0.0.1:18184")

	got := manager.Config()
	got.Target.Models[0] = "mutated"

	if manager.Config().Target.Models[0] == "mutated" {
		t.Fatal("Config() returned a slice aliased with the stored configuration")
	}

	updated := validConfig()
	updated.Target.Models = []string{"m2"}
	manager.UpdateConfig(updated)
	updated.Target.Models[0] = "mutated"

	if manager.Config().Target.Models[0] == "mutated" {
		t.Fatal("UpdateConfig() aliased the caller's slice")
	}
}

func TestManagerPrepareLoggerFeedsTheLogBuffer(t *testing.T) {
	restoreDefaultLogger(t)

	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	if err := manager.PrepareLogger(); err != nil {
		t.Fatalf("PrepareLogger() = %v, want nil", err)
	}
	slog.Warn("pool not reachable", "address", "gateway.lan")

	lines := manager.logs.Lines(0)
	if len(lines) != 1 {
		t.Fatalf("the log buffer holds %d lines, want 1: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0].Line, `"msg":"pool not reachable"`) ||
		!strings.Contains(lines[0].Line, `"address":"gateway.lan"`) {
		t.Fatalf("buffered line = %q, want the JSON record of the warning", lines[0].Line)
	}
}

func TestManagerPrepareLoggerRejectsUnknownLevel(t *testing.T) {
	restoreDefaultLogger(t)

	manager := NewManager(Configuration{Logger: LoggerConfiguration{Level: "verbose"}}, "", "127.0.0.1:18184")
	if err := manager.PrepareLogger(); err == nil {
		t.Fatal("PrepareLogger() = nil, want a parse error for an unknown level")
	}
}

func TestManagerStartLogsToTheBuffer(t *testing.T) {
	restoreDefaultLogger(t)

	register, _ := newRegisterServer(t, "key")
	opened := make(chan net.Conn, 4)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) { opened <- conn })

	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), "", "127.0.0.1:18184")
	t.Cleanup(func() {
		manager.Stop()
		for len(opened) > 0 {
			(<-opened).Close()
		}
	})

	if err := manager.Start(); err != nil {
		t.Fatalf("Start() = %v, want nil", err)
	}

	lines := manager.logs.Lines(0)
	if len(lines) == 0 {
		t.Fatal("Start() wrote nothing to the console's log buffer")
	}
	found := false
	for _, line := range lines {
		if strings.Contains(line.Line, "connector started") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("buffered lines = %v, want the start record", lines)
	}

	// The console polls with the sequence number of the last line it has seen:
	// there is nothing new to fetch.
	if got := manager.logs.Lines(manager.logs.LastSeq()); len(got) != 0 {
		t.Fatalf("Lines(LastSeq()) = %v, want nothing", got)
	}
}

func TestManagerSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connector.json")
	manager := NewManager(validConfig(), path, "127.0.0.1:18184")

	updated := validConfig()
	updated.Target.Models = []string{"m2"}
	manager.UpdateConfig(updated)

	if err := manager.Save(); err != nil {
		t.Fatalf("Save() = %v, want nil", err)
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() = %v, want nil", err)
	}
	if !reflect.DeepEqual(loaded.Target.Models, []string{"m2"}) {
		t.Fatalf("saved models = %v, want [m2]", loaded.Target.Models)
	}
}

func TestManagerSaveWithoutPath(t *testing.T) {
	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	manager.UpdateConfig(validConfig())

	if err := manager.Save(); err == nil {
		t.Fatal("Save() = nil, want an error when no path is configured")
	}
	// A failed write leaves the configuration unsaved, which is what the
	// console reports as "Unsaved: yes".
	if !manager.Status().ConfigDirty {
		t.Fatal("ConfigDirty = false after a failed Save, want true")
	}
}

// TestManagerDirtyTracksTheFile covers the console's "Unsaved" row: the
// configuration counts as dirty until a save writes it out, so starting the
// connector alone (which applies it in memory) does not clear the flag.
func TestManagerDirtyTracksTheFile(t *testing.T) {
	register, _ := newRegisterServer(t, "key")
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) {
		t.Cleanup(func() { conn.Close() })
	})

	path := filepath.Join(t.TempDir(), "connector.json")
	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), path, "127.0.0.1:18184")

	if manager.Status().ConfigDirty {
		t.Fatal("ConfigDirty = true on a fresh manager, want false")
	}

	updated := validConfig()
	updated.Target.Models = []string{"m2"}
	manager.UpdateConfig(updated)
	if !manager.Status().ConfigDirty {
		t.Fatal("ConfigDirty = false after UpdateConfig, want true")
	}

	if err := manager.Start(); err != nil {
		t.Fatalf("Start() = %v, want nil", err)
	}
	t.Cleanup(func() { manager.Stop() })
	if !manager.Status().ConfigDirty {
		t.Fatal("ConfigDirty = false after Start, want true until the file is written")
	}

	if err := manager.Save(); err != nil {
		t.Fatalf("Save() = %v, want nil", err)
	}
	if manager.Status().ConfigDirty {
		t.Fatal("ConfigDirty = true after Save, want false")
	}
}
