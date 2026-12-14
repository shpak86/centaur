package connector

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/shpak86/centaur/internal/tunnel"
)

// shutdownTimeout limits the time given to the tunnel client for a graceful
// stop (in-flight requests over already-established tunnels).
const shutdownTimeout = 10 * time.Second

// Status is a snapshot of the connector runtime, served to the web console.
type Status struct {
	// Running reports whether the tunnel client is currently serving.
	Running bool `json:"running"`
	// UptimeSeconds is how long the tunnel client has been running, or 0 when
	// it is stopped.
	UptimeSeconds int64 `json:"uptimeSeconds"`
	// PoolAddress is the gateway host the connector dials.
	PoolAddress string `json:"poolAddress"`
	// TunnelPort is the gateway's TCP tunnel port.
	TunnelPort int `json:"tunnelPort"`
	// ApiPort is the gateway's pool HTTP API port.
	ApiPort int `json:"apiPort"`
	// TargetAddress is the local inference backend URL.
	TargetAddress string `json:"targetAddress"`
	// Models are the models the connector advertises.
	Models []string `json:"models"`
	// Tunnels is the configured number of concurrent tunnels.
	Tunnels int `json:"tunnels"`
	// ConfigPath is the configuration file path, if known.
	ConfigPath string `json:"configPath"`
	// WebAddress is the listen address of this console.
	WebAddress string `json:"webAddress"`
	// ConfigDirty reports whether the configuration in memory differs from the
	// one on disk: it is set by every edit and cleared by a successful save.
	ConfigDirty bool `json:"configDirty"`
	// LastError is the last start failure, if any.
	LastError string `json:"lastError"`
}

// Manager owns the connector's runtime: it builds and runs the tunnel client
// and exposes start/stop/restart and live configuration to the web console.
// All methods are safe for concurrent use.
type Manager struct {
	mu sync.Mutex

	config  Configuration
	path    string // configuration file path; empty when unknown
	webAddr string // resolved web console listen address

	client    *tunnel.Client
	served    chan struct{}
	startedAt time.Time
	lastError string
	dirty     bool       // configuration differs from the file on disk
	logs      *LogBuffer // recent output, shown by the console's log panel
}

// NewManager creates a Manager that starts the tunnel client from config and
// persists edits to path (may be empty). webAddr is the resolved console
// listen address, reported in Status. Unset pool ports are filled in with
// their defaults.
func NewManager(config Configuration, path, webAddr string) *Manager {
	return &Manager{
		config:  config.withDefaults().deepCopy(),
		path:    path,
		webAddr: webAddr,
		logs:    newLogBuffer(),
	}
}

// Config returns a copy of the current configuration.
func (m *Manager) Config() Configuration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.config.deepCopy()
}

// UpdateConfig replaces the in-memory configuration. Unset pool ports are
// filled in with their defaults. It neither starts nor stops the client: call
// Start or Restart to apply it. The web.address change takes effect only on
// the next connector restart.
func (m *Manager) UpdateConfig(config Configuration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.config = config.withDefaults().deepCopy()
	m.dirty = true
}

// Save writes the current configuration back to the configuration file. The
// write is the only thing that marks the configuration as saved: the dirty flag
// stays set while the file still holds older settings, which the console shows
// as "Unsaved: yes".
func (m *Manager) Save() error {
	m.mu.Lock()
	config := m.config.deepCopy()
	path := m.path
	m.mu.Unlock()

	if err := config.Save(path); err != nil {
		return err
	}

	m.mu.Lock()
	m.dirty = false
	m.mu.Unlock()
	return nil
}

// Start validates the configuration and starts the tunnel client, if it is not
// already running. It does not touch the file: the configuration stays dirty
// until Save writes it.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.client != nil {
		return fmt.Errorf("connector is already running")
	}
	if err := m.config.Validate(); err != nil {
		m.lastError = err.Error()
		return err
	}
	if err := m.PrepareLogger(); err != nil {
		m.lastError = err.Error()
		return err
	}

	// target.responseHeaderTimeout is pre-validated by Validate, so a parse
	// error here is impossible in practice.
	var responseHeaderTimeout time.Duration
	if m.config.Target.ResponseHeaderTimeout != "" {
		parsed, err := time.ParseDuration(m.config.Target.ResponseHeaderTimeout)
		if err != nil {
			m.lastError = err.Error()
			return fmt.Errorf("parse target.responseHeaderTimeout: %w", err)
		}
		responseHeaderTimeout = parsed
	}

	apiAddress, tunnelAddress := m.config.poolAddresses()
	client := tunnel.NewClient(
		apiAddress,
		tunnelAddress,
		m.config.Target.Address,
		m.config.Pool.ApiKey,
		m.config.Target.Models,
		m.config.Pool.Tunnels,
		responseHeaderTimeout,
	)

	served := make(chan struct{})
	m.client = client
	m.served = served
	m.startedAt = time.Now()
	m.lastError = ""

	go func() {
		defer close(served)
		client.Serve()
	}()

	slog.Info("connector started",
		"poolApiAddress", apiAddress,
		"poolAddress", tunnelAddress,
		"targetAddress", m.config.Target.Address,
	)
	return nil
}

// Stop stops the tunnel client and waits for it to finish. It is a no-op when
// the client is not running.
func (m *Manager) Stop() error {
	m.mu.Lock()
	client := m.client
	served := m.served
	m.client = nil
	m.served = nil
	m.mu.Unlock()

	if client == nil {
		return nil
	}
	slog.Info("connector stopping")

	// Close cancels the client's context: new tunnels are no longer brought
	// up, and the current one is given shutdownTimeout to finish.
	client.Close()

	select {
	case <-served:
	case <-time.After(shutdownTimeout):
		return fmt.Errorf("connector did not stop in time (%s)", shutdownTimeout)
	}
	return nil
}

// Restart stops the tunnel client and starts it again with the current
// configuration, applying any changes made since the last start.
func (m *Manager) Restart() error {
	if err := m.Stop(); err != nil {
		return err
	}
	return m.Start()
}

// Status returns a snapshot of the current runtime state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	status := Status{
		PoolAddress:   m.config.Pool.Address,
		TunnelPort:    m.config.Pool.TunnelPort,
		ApiPort:       m.config.Pool.ApiPort,
		TargetAddress: m.config.Target.Address,
		Models:        append([]string(nil), m.config.Target.Models...),
		Tunnels:       m.config.Pool.Tunnels,
		ConfigPath:    m.path,
		WebAddress:    m.webAddr,
		ConfigDirty:   m.dirty,
		LastError:     m.lastError,
	}
	if m.client != nil {
		status.Running = true
		status.UptimeSeconds = int64(time.Since(m.startedAt).Seconds())
	}
	return status
}

// deepCopy returns a copy of the configuration with its own Models slice, so
// callers cannot mutate the stored configuration (or each other) through the
// shared backing array.
func (c Configuration) deepCopy() Configuration {
	c.Target.Models = append([]string(nil), c.Target.Models...)
	return c
}

// PrepareLogger installs the process-wide JSON logger with the configured
// level; an empty level means info. Every record goes to stdout (journald
// under systemd, `docker logs` in a container) and into the in-memory buffer
// behind the console's log panel, so the panel shows the same recent lines.
//
// The entry point calls it before the console comes up; Start calls it again
// so the level of the configuration in effect at start time wins. It reads the
// stored configuration without locking, hence it must not run concurrently
// with UpdateConfig: the entry point calls it before the console serves
// requests, and Start calls it while holding the lock.
func (m *Manager) PrepareLogger() error {
	level := slog.LevelInfo
	if m.config.Logger.Level != "" {
		if err := level.UnmarshalText([]byte(m.config.Logger.Level)); err != nil {
			return fmt.Errorf("parse logger level %q: %w", m.config.Logger.Level, err)
		}
	}

	handler := slog.NewJSONHandler(io.MultiWriter(os.Stdout, m.logs), &slog.HandlerOptions{Level: level})
	slog.SetDefault(slog.New(handler))

	return nil
}
