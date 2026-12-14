// Package connector owns the connector's runtime management and its web control
// console: loading, validating and saving the configuration, starting and
// stopping the tunnel client, and exposing status and control over HTTP.
package connector

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The connector's defaults for the gateway ports. They are used when
// pool.tunnelPort or pool.apiPort is unset, and they match the Gateway's own
// defaults (pool.address :18181, pool.apiAddress :18182) and the shipped
// configuration files, so an empty port field in the console means "the
// standard gateway port".
const (
	defaultTunnelPort = 18181
	defaultApiPort    = 18182
)

// Configuration describes the contents of the connector configuration file
// passed to -config (default /etc/centaur/connector.json).
type Configuration struct {
	Logger LoggerConfiguration `json:"logger"`
	Web    WebConfiguration    `json:"web"`
	Pool   PoolConfiguration   `json:"pool"`
	Target TargetConfiguration `json:"target"`
}

// LoggerConfiguration describes the logger settings.
type LoggerConfiguration struct {
	// Level is the log level: debug, info, warn or error.
	Level string `json:"level"`
}

// WebConfiguration describes the web control console listener.
type WebConfiguration struct {
	// Address is the listen address of the web console (host:port, no
	// scheme). It is separate from the gateway addresses so the console can
	// be bound to loopback and administered independently. A change to it
	// takes effect only on the next connector restart, not on Restart of the
	// tunnel client.
	Address string `json:"address"`
}

// PoolConfiguration describes the tunnel pool the connector connects to.
type PoolConfiguration struct {
	// Address is the gateway host (a name or an IP literal), without a port
	// and without a scheme: the connector appends the ports below itself.
	// The Gateway's own pool.address does include a port, so pasting it here
	// is a mistake Validate reports.
	Address string `json:"address"`
	// TunnelPort is the gateway's TCP tunnel port. An unset (zero) value
	// means the default, 18181.
	TunnelPort int `json:"tunnelPort"`
	// ApiPort is the gateway's pool HTTP API port. An unset (zero) value
	// means the default, 18182.
	ApiPort int    `json:"apiPort"`
	ApiKey  string `json:"key"`
	Tunnels int    `json:"tunnels"`
}

// TargetConfiguration describes the local service requests are proxied to.
type TargetConfiguration struct {
	// Address is the URL of the local service (for example, Ollama) that the
	// connector proxies tunnel requests to.
	Address string   `json:"address"`
	Models  []string `json:"models"`
	// ResponseHeaderTimeout is how long to wait for the backend's first
	// response byte, as a Go duration string (for example "5m"). Empty means
	// the built-in default (30s). Raise it for slow models when the client
	// sends stream:false: the backend then sends nothing until the whole
	// generation is done, so the request would otherwise fail with 502.
	ResponseHeaderTimeout string `json:"responseHeaderTimeout"`
}

// LoadConfig reads and parses the configuration file. Unset pool ports are
// filled in with their defaults (18181 and 18182). It does not validate: a
// partial or incomplete file is accepted so that the web console can start and
// the user can fix it. Validation happens in Validate, right before the tunnel
// client is started.
func LoadConfig(path string) (Configuration, error) {
	var config Configuration

	data, err := os.ReadFile(path)
	if err != nil {
		return config.withDefaults(), fmt.Errorf("read config %q: %w", path, err)
	}

	if err := json.Unmarshal(data, &config); err != nil {
		return config.withDefaults(), fmt.Errorf("parse config %q: %w", path, err)
	}

	return config.withDefaults(), nil
}

// withDefaults returns a copy of the configuration with the pool ports filled
// in when they are unset, so that an empty port field means "the standard
// gateway port" rather than an invalid configuration.
func (c Configuration) withDefaults() Configuration {
	if c.Pool.TunnelPort == 0 {
		c.Pool.TunnelPort = defaultTunnelPort
	}
	if c.Pool.ApiPort == 0 {
		c.Pool.ApiPort = defaultApiPort
	}
	return c
}

// poolAddresses returns the addresses the tunnel client dials: the gateway
// pool API URL and the TCP tunnel address. The ports come from
// pool.apiPort/pool.tunnelPort, and net.JoinHostPort brackets an IPv6 literal,
// so every host accepted by Validate yields an address that parses.
func (c Configuration) poolAddresses() (apiAddress, tunnelAddress string) {
	host := strings.Trim(c.Pool.Address, "[]")
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.Pool.ApiPort)),
		net.JoinHostPort(host, strconv.Itoa(c.Pool.TunnelPort))
}

// Validate checks that the configuration has everything needed to start the
// tunnel client. It is called before Start rather than at load time: the web
// console accepts an incomplete configuration and lets the user fill it in.
func (c Configuration) Validate() error {
	switch {
	case c.Pool.Address == "":
		return fmt.Errorf("pool.address is required")
	// The connector builds the addresses it dials as http://<address>:<port>
	// and <address>:<port>, so the host must not carry a port or a scheme of
	// its own: otherwise the client would fail later with a parse error such
	// as invalid port ":18181:18182" after host.
	case strings.Contains(c.Pool.Address, "://"):
		return fmt.Errorf("pool.address must be a host without a scheme like 127.0.0.1, got %q", c.Pool.Address)
	case !isBareHost(c.Pool.Address):
		return fmt.Errorf("pool.address must be a host without a port like 127.0.0.1, got %q (the ports are pool.tunnelPort and pool.apiPort)", c.Pool.Address)
	case c.Pool.ApiPort < 1 || c.Pool.ApiPort > 65535:
		return fmt.Errorf("pool.apiPort must be in range 1...65535")
	case c.Pool.TunnelPort < 1 || c.Pool.TunnelPort > 65535:
		return fmt.Errorf("pool.tunnelPort must be in range 1...65535")
	case c.Target.Address == "":
		return fmt.Errorf("target.address is required")
	case !isURL(c.Target.Address):
		return fmt.Errorf("target.address must be an URL with scheme like http://127.0.0.1:11434, got %q", c.Target.Address)
	case c.Target.ResponseHeaderTimeout != "" && !isDuration(c.Target.ResponseHeaderTimeout):
		return fmt.Errorf("target.responseHeaderTimeout must be a duration like 5m or 300s, got %q", c.Target.ResponseHeaderTimeout)
	case c.Pool.Tunnels <= 0:
		return fmt.Errorf("pool.tunnels must be positive, got %d", c.Pool.Tunnels)
	}
	return nil
}

// Validate checks the web console listen address. It is validated separately
// from Validate because the console must come up even when the tunnel
// configuration is incomplete.
func (c WebConfiguration) Validate() error {
	switch {
	case c.Address == "":
		return fmt.Errorf("web.address is required")
	// This is a listen address, not a URL: a server with a scheme in its
	// address simply would not start.
	case strings.Contains(c.Address, "://"):
		return fmt.Errorf("web.address must be a listen address like 127.0.0.1:18184, got URL %q", c.Address)
	}
	return nil
}

// Save writes the configuration back to path atomically (a temporary file is
// renamed into place), so a crash mid-write cannot leave a truncated file. The
// temporary file is created with 0600 because the configuration holds the pool
// key. It is an error to save without a path.
func (c Configuration) Save(path string) error {
	if path == "" {
		return fmt.Errorf("no config path to save to")
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(path), ".connector-*.json")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename below has succeeded

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace config %q: %w", path, err)
	}
	return nil
}

// isBareHost reports whether address is a host name or an IP literal without a
// port. The connector appends the ports itself, so a host:port value would
// produce addresses like "http://127.0.0.1:18181:18182". An IPv6 literal keeps
// its colons (netip recognises it, with or without brackets); any other colon
// means the value carries a port.
func isBareHost(address string) bool {
	if _, err := netip.ParseAddr(strings.Trim(address, "[]")); err == nil {
		return true
	}
	return !strings.Contains(address, ":")
}

// isURL reports whether address is an absolute URL with a scheme and host.
func isURL(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// isDuration reports whether s parses as a Go duration (for example "5m").
func isDuration(s string) bool {
	_, err := time.ParseDuration(s)
	return err == nil
}
