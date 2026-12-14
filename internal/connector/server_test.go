package connector

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// newTestServer creates the console around manager and serves it with httptest.
func newTestServer(t *testing.T, manager *Manager) *httptest.Server {
	t.Helper()

	console := NewServer("127.0.0.1:0", manager)
	ts := httptest.NewServer(console.httpServer.Handler)
	t.Cleanup(ts.Close)
	return ts
}

// doJSON performs a request with an optional JSON body and returns the response
// and its body.
func doJSON(t *testing.T, method, url string, body any) (*http.Response, []byte) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, data
}

func TestServerIndex(t *testing.T) {
	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	resp, body := doJSON(t, http.MethodGet, ts.URL+"/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(string(body), "Centaur Connector") {
		t.Fatal("index page does not look like the console")
	}
	if !strings.Contains(string(body), `id="logs"`) {
		t.Fatal("index page has no log panel")
	}
	// The running/stopped badge belongs to the Status panel, not to the page
	// header, where it used to be.
	page := string(body)
	headerStart, headerEnd := strings.Index(page, "<header>"), strings.Index(page, "</header>")
	if headerStart >= 0 && headerEnd > headerStart && strings.Contains(page[headerStart:headerEnd], `id="state"`) {
		t.Fatal("the running badge is in the page header, want it in the Status panel")
	}
	statusAt := strings.Index(page, "<h2>Status</h2>")
	badgeAt := strings.Index(page, `id="state"`)
	rowsAt := strings.Index(page, `id="st-tunnels"`)
	if statusAt < 0 || badgeAt < statusAt || rowsAt < 0 || badgeAt > rowsAt {
		t.Fatalf("the running badge is not in the Status panel (heading=%d, badge=%d, rows=%d)",
			statusAt, badgeAt, rowsAt)
	}
	// The theme toggle starts in the light theme, remembers the choice in
	// localStorage, and applies it again before the first paint.
	if !strings.Contains(page, `<html lang="en" data-theme="light">`) {
		t.Fatal("index page does not default to the light theme")
	}
	if !strings.Contains(page, `id="btn-theme"`) {
		t.Fatal("index page has no theme toggle")
	}
	if !strings.Contains(page, `localStorage.setItem(THEME_KEY`) {
		t.Fatal("index page does not store the chosen theme")
	}
	bootAt, bodyAt := strings.Index(page, `localStorage.getItem("centaur-theme")`), strings.Index(page, "<body>")
	if bootAt < 0 || bodyAt < 0 || bootAt > bodyAt {
		t.Fatal("index page does not apply the stored theme before the first paint")
	}
	// The theme switch is an icon-only toggle, not a labelled button.
	if !strings.Contains(page, `id="btn-theme" type="button"`) || !strings.Contains(page, `aria-label="Dark theme"`) {
		t.Fatal("index page does not label the theme toggle as an icon button")
	}
	// The console offers Start and Stop only: renderStatus() greys out the one
	// that matches the current state.
	if strings.Contains(page, `id="btn-restart"`) {
		t.Fatal("index page still has a Restart button")
	}
	// Start is the only action that reads the form — there is no separate Apply
	// — and it writes the form to the config file, so the file and the running
	// connector hold the same settings.
	if strings.Contains(page, `id="btn-apply"`) || strings.Contains(page, `id="btn-save-file"`) {
		t.Fatal("index page still has an Apply button")
	}
	if !strings.Contains(page, `() => startConnector()`) {
		t.Fatal("the Start button does not run startConnector")
	}
	if !strings.Contains(page, `api("/api/save", "POST")`) {
		t.Fatal("starting the connector does not save the configuration")
	}
	// The pool key is shown as stored rather than masked.
	if !strings.Contains(page, `id="pool-key" type="text"`) {
		t.Fatal("index page does not show the pool key in plain text")
	}

	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /missing = %d, want %d", resp.StatusCode, http.StatusNotFound)
	}
}

func TestServerHealthz(t *testing.T) {
	ts := newTestServer(t, NewManager(validConfig(), "", "127.0.0.1:18184"))

	resp, body := doJSON(t, http.MethodGet, ts.URL+"/healthz", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if strings.TrimSpace(string(body)) != "ok" {
		t.Fatalf("GET /healthz body = %q, want %q", body, "ok")
	}
}

func TestServerStatus(t *testing.T) {
	manager := NewManager(validConfig(), "/etc/centaur/connector.json", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	resp, body := doJSON(t, http.MethodGet, ts.URL+"/api/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	var status Status
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Running {
		t.Fatal("status.running = true, want false before Start")
	}
	if status.ConfigPath != "/etc/centaur/connector.json" {
		t.Fatalf("status.configPath = %q", status.ConfigPath)
	}
	if status.WebAddress != "127.0.0.1:18184" {
		t.Fatalf("status.webAddress = %q", status.WebAddress)
	}
}

func TestServerConfigGetAndPost(t *testing.T) {
	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	resp, body := doJSON(t, http.MethodGet, ts.URL+"/api/config", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var got Configuration
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if got.Pool.Address != "gateway.lan" {
		t.Fatalf("config.pool.address = %q, want %q", got.Pool.Address, "gateway.lan")
	}

	updated := validConfig()
	updated.Pool.Address = "other.lan"
	updated.Target.Models = []string{"m2"}
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/api/config", updated)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/config = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var result actionResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if !result.Ok || result.Error != "" {
		t.Fatalf("POST /api/config result = %+v, want ok with no error", result)
	}
	if manager.Config().Pool.Address != "other.lan" {
		t.Fatal("POST /api/config did not update the manager")
	}

	// An incomplete configuration is stored, but the response reports that it
	// cannot be started.
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/api/config", Configuration{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST incomplete config = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if !result.Ok || result.Error == "" {
		t.Fatalf("POST incomplete config result = %+v, want ok with a validation error", result)
	}
	// The console posts 0 for a port the user left empty: the manager fills in
	// the gateway defaults.
	if stored := manager.Config(); stored.Pool.TunnelPort != defaultTunnelPort || stored.Pool.ApiPort != defaultApiPort {
		t.Fatalf("POST /api/config stored pool ports %d/%d, want the defaults %d/%d",
			stored.Pool.TunnelPort, stored.Pool.ApiPort, defaultTunnelPort, defaultApiPort)
	}
}

func TestServerConfigPostFillsDefaultPorts(t *testing.T) {
	manager := NewManager(Configuration{}, "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	// Complete except for the ports: the server fills in the defaults, so the
	// configuration must be reported as startable rather than rejected.
	body := map[string]any{
		"pool":   map[string]any{"address": "gateway.lan", "key": "key", "tunnels": 2},
		"target": map[string]any{"address": "http://127.0.0.1:11434", "models": []string{"m"}},
	}
	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/config", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/config = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var result actionResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if !result.Ok || result.Error != "" {
		t.Fatalf("POST /api/config result = %+v, want ok with no error", result)
	}

	stored := manager.Config()
	if stored.Pool.TunnelPort != defaultTunnelPort || stored.Pool.ApiPort != defaultApiPort {
		t.Fatalf("stored pool ports = %d/%d, want the defaults %d/%d",
			stored.Pool.TunnelPort, stored.Pool.ApiPort, defaultTunnelPort, defaultApiPort)
	}
}

func TestServerConfigPostRejectsAddressWithPort(t *testing.T) {
	manager := NewManager(Configuration{}, "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	// The Gateway's own pool.address is host:port, so pasting it into the
	// console's Address field is an easy mistake: the response must explain
	// it instead of letting the client fail later with a cryptic parse error.
	updated := validConfig()
	updated.Pool.Address = "127.0.0.1:18181"
	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/config", updated)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/config = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var result actionResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if !result.Ok || !strings.Contains(result.Error, "without a port") {
		t.Fatalf("POST /api/config result = %+v, want ok with a %q error", result, "without a port")
	}

	// Starting reports the same error rather than dialling broken addresses.
	if err := manager.Start(); err == nil || !strings.Contains(err.Error(), "without a port") {
		t.Fatalf("Start() = %v, want a %q error", err, "without a port")
	}
}

func TestServerLogs(t *testing.T) {
	restoreDefaultLogger(t)

	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	// The panel shows what the logger writes, so install it the way the entry
	// point does and emit records like the runtime does.
	if err := manager.PrepareLogger(); err != nil {
		t.Fatalf("PrepareLogger() = %v, want nil", err)
	}
	slog.Warn("pool not reachable", "address", "gateway.lan")

	resp, body := doJSON(t, http.MethodGet, ts.URL+"/api/logs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/logs = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var page logsResponse
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode logs response: %v", err)
	}
	if page.Capacity != logCapacity {
		t.Fatalf("logs.capacity = %d, want %d", page.Capacity, logCapacity)
	}
	if page.Seq != 1 {
		t.Fatalf("logs.seq = %d, want 1", page.Seq)
	}
	if len(page.Lines) != 1 {
		t.Fatalf("logs.lines = %v, want the one record", page.Lines)
	}
	if line := page.Lines[0]; line.Seq != 1 || !strings.Contains(line.Line, `"msg":"pool not reachable"`) {
		t.Fatalf("logs.lines[0] = %+v, want the JSON record of the warning", line)
	}

	// Polling with the last sequence number returns nothing while there is no
	// new output, and only the new lines once there is.
	resp, body = doJSON(t, http.MethodGet, ts.URL+"/api/logs?since=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/logs?since=1 = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode logs response: %v", err)
	}
	if len(page.Lines) != 0 {
		t.Fatalf("logs.lines = %v, want nothing new", page.Lines)
	}

	slog.Info("connector started")
	_, body = doJSON(t, http.MethodGet, ts.URL+"/api/logs?since=1", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode logs response: %v", err)
	}
	if len(page.Lines) != 1 || page.Lines[0].Seq != 2 || !strings.Contains(page.Lines[0].Line, `"msg":"connector started"`) {
		t.Fatalf("logs.lines = %+v, want only the record written after since", page.Lines)
	}

	// A malformed sequence number is a client error, not an empty page.
	resp, body = doJSON(t, http.MethodGet, ts.URL+"/api/logs?since=abc", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET /api/logs?since=abc = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
	var result actionResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if result.Ok || result.Error == "" {
		t.Fatalf("GET /api/logs?since=abc result = %+v, want an error", result)
	}
}

func TestServerStartStopRestart(t *testing.T) {
	register, _ := newRegisterServer(t, "key")
	opened := make(chan net.Conn, 4)
	tunnelAddr := newTunnelPool(t, func(conn net.Conn) { opened <- conn })

	manager := NewManager(configForGateway(t, register.URL, tunnelAddr), "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)
	t.Cleanup(func() {
		manager.Stop()
		for len(opened) > 0 {
			(<-opened).Close()
		}
	})

	resp, _ := doJSON(t, http.MethodPost, ts.URL+"/api/start", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/start = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !manager.Status().Running {
		t.Fatal("connector is not running after POST /api/start")
	}

	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/restart", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/restart = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !manager.Status().Running {
		t.Fatal("connector is not running after POST /api/restart")
	}

	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/stop", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/stop = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if manager.Status().Running {
		t.Fatal("connector is still running after POST /api/stop")
	}
}

func TestServerStartInvalidConfig(t *testing.T) {
	manager := NewManager(Configuration{}, "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	resp, body := doJSON(t, http.MethodPost, ts.URL+"/api/start", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /api/start = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}

	var result actionResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode action result: %v", err)
	}
	if result.Ok || result.Error == "" {
		t.Fatalf("POST /api/start result = %+v, want a validation error", result)
	}
}

func TestServerSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connector.json")
	manager := NewManager(validConfig(), path, "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	updated := validConfig()
	updated.Target.Models = []string{"m2"}
	if resp, _ := doJSON(t, http.MethodPost, ts.URL+"/api/config", updated); resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/config = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	resp, _ := doJSON(t, http.MethodPost, ts.URL+"/api/save", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/save = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() = %v, want nil", err)
	}
	if len(loaded.Target.Models) != 1 || loaded.Target.Models[0] != "m2" {
		t.Fatalf("saved models = %v, want [m2]", loaded.Target.Models)
	}
}

func TestServerSaveWithoutPathFails(t *testing.T) {
	manager := NewManager(validConfig(), "", "127.0.0.1:18184")
	ts := newTestServer(t, manager)

	resp, _ := doJSON(t, http.MethodPost, ts.URL+"/api/save", nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("POST /api/save = %d, want %d", resp.StatusCode, http.StatusInternalServerError)
	}
}

func TestServerMethodNotAllowed(t *testing.T) {
	ts := newTestServer(t, NewManager(validConfig(), "", "127.0.0.1:18184"))

	requests := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/start"},
		{http.MethodGet, "/api/stop"},
		{http.MethodGet, "/api/restart"},
		{http.MethodGet, "/api/save"},
		{http.MethodPost, "/api/status"},
		{http.MethodPost, "/api/logs"},
		{http.MethodDelete, "/api/config"},
	}

	for _, request := range requests {
		t.Run(request.method+" "+request.path, func(t *testing.T) {
			resp, _ := doJSON(t, request.method, ts.URL+request.path, nil)
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s = %d, want %d", request.method, request.path, resp.StatusCode, http.StatusMethodNotAllowed)
			}
			if allow := resp.Header.Get("Allow"); allow == "" {
				t.Fatalf("%s %s: Allow header is empty", request.method, request.path)
			}
		})
	}
}
