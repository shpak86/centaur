package connector

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// validConfig returns a complete configuration that passes Validate.
func validConfig() Configuration {
	return Configuration{
		Logger: LoggerConfiguration{Level: "info"},
		Web:    WebConfiguration{Address: "127.0.0.1:18184"},
		Pool: PoolConfiguration{
			Address:    "gateway.lan",
			TunnelPort: 18181,
			ApiPort:    18182,
			ApiKey:     "key",
			Tunnels:    2,
		},
		Target: TargetConfiguration{
			Address:               "http://127.0.0.1:11434",
			Models:                []string{"llama3.2:1b"},
			ResponseHeaderTimeout: "5m",
		},
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Configuration)
		wantErr bool
	}{
		{"valid", func(*Configuration) {}, false},
		{"timeout empty is allowed", func(c *Configuration) { c.Target.ResponseHeaderTimeout = "" }, false},
		{"missing pool address", func(c *Configuration) { c.Pool.Address = "" }, true},
		// The Gateway's pool.address is host:port; the connector's must be a
		// bare host, otherwise the client dials http://host:18181:18182.
		{"pool address with port", func(c *Configuration) { c.Pool.Address = "127.0.0.1:18181" }, true},
		{"pool address with scheme", func(c *Configuration) { c.Pool.Address = "http://127.0.0.1" }, true},
		{"pool address is an IPv4 literal", func(c *Configuration) { c.Pool.Address = "127.0.0.1" }, false},
		{"pool address is a bracketed IPv6 literal", func(c *Configuration) { c.Pool.Address = "[::1]" }, false},
		{"pool address is an IPv6 literal", func(c *Configuration) { c.Pool.Address = "::1" }, false},
		{"api port out of range", func(c *Configuration) { c.Pool.ApiPort = 0 }, true},
		{"tunnel port out of range", func(c *Configuration) { c.Pool.TunnelPort = 70000 }, true},
		{"missing target address", func(c *Configuration) { c.Target.Address = "" }, true},
		{"target address without scheme", func(c *Configuration) { c.Target.Address = "127.0.0.1:11434" }, true},
		{"bad timeout", func(c *Configuration) { c.Target.ResponseHeaderTimeout = "5 minutes" }, true},
		{"zero tunnels", func(c *Configuration) { c.Pool.Tunnels = 0 }, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := validConfig()
			tc.mutate(&config)
			err := config.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestPoolAddresses(t *testing.T) {
	tests := []struct {
		name       string
		host       string
		wantAPI    string
		wantTunnel string
	}{
		{"host name", "gateway.lan", "http://gateway.lan:18182", "gateway.lan:18181"},
		{"ipv4 literal", "127.0.0.1", "http://127.0.0.1:18182", "127.0.0.1:18181"},
		{"ipv6 literal", "::1", "http://[::1]:18182", "[::1]:18181"},
		{"bracketed ipv6 literal", "[::1]", "http://[::1]:18182", "[::1]:18181"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := validConfig()
			config.Pool.Address = tc.host

			apiAddress, tunnelAddress := config.poolAddresses()
			if apiAddress != tc.wantAPI {
				t.Errorf("poolAddresses() apiAddress = %q, want %q", apiAddress, tc.wantAPI)
			}
			if tunnelAddress != tc.wantTunnel {
				t.Errorf("poolAddresses() tunnelAddress = %q, want %q", tunnelAddress, tc.wantTunnel)
			}
			// Both addresses must be parseable: this is what the client does
			// with them, and an unparsable API address is exactly the failure
			// this check exists to prevent.
			if _, err := url.Parse(apiAddress); err != nil {
				t.Errorf("parse api address %q: %v", apiAddress, err)
			}
			if _, _, err := net.SplitHostPort(tunnelAddress); err != nil {
				t.Errorf("split tunnel address %q: %v", tunnelAddress, err)
			}
		})
	}
}

func TestWebValidate(t *testing.T) {
	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{"loopback", "127.0.0.1:18184", false},
		{"wildcard", "0.0.0.0:18184", false},
		{"empty", "", true},
		{"url instead of address", "http://127.0.0.1:18184", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := WebConfiguration{Address: tc.address}.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()

	t.Run("valid file", func(t *testing.T) {
		path := filepath.Join(dir, "connector.json")
		config := validConfig()
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}

		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() = %v, want nil", err)
		}
		if loaded.Pool.Address != config.Pool.Address {
			t.Fatalf("pool.address = %q, want %q", loaded.Pool.Address, config.Pool.Address)
		}
		if loaded.Web.Address != config.Web.Address {
			t.Fatalf("web.address = %q, want %q", loaded.Web.Address, config.Web.Address)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if _, err := LoadConfig(filepath.Join(dir, "absent.json")); err == nil {
			t.Fatal("LoadConfig() = nil, want an error")
		}
	})

	t.Run("broken JSON", func(t *testing.T) {
		path := filepath.Join(dir, "broken.json")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Fatal("LoadConfig() = nil, want an error")
		}
	})

	t.Run("incomplete file still loads", func(t *testing.T) {
		// The console relies on this: a partial file must load so the UI can
		// start and the user can complete it.
		path := filepath.Join(dir, "partial.json")
		if err := os.WriteFile(path, []byte(`{"web":{"address":"127.0.0.1:18184"}}`), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() = %v, want nil", err)
		}
		if loaded.Web.Address != "127.0.0.1:18184" {
			t.Fatalf("web.address = %q, want %q", loaded.Web.Address, "127.0.0.1:18184")
		}
		// Ports missing from the file fall back to the gateway defaults.
		if loaded.Pool.TunnelPort != defaultTunnelPort {
			t.Fatalf("pool.tunnelPort = %d, want the default %d", loaded.Pool.TunnelPort, defaultTunnelPort)
		}
		if loaded.Pool.ApiPort != defaultApiPort {
			t.Fatalf("pool.apiPort = %d, want the default %d", loaded.Pool.ApiPort, defaultApiPort)
		}
	})

	t.Run("explicit ports are preserved", func(t *testing.T) {
		path := filepath.Join(dir, "ports.json")
		body := `{"pool":{"address":"gateway.lan","tunnelPort":19000,"apiPort":19001}}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() = %v, want nil", err)
		}
		if loaded.Pool.TunnelPort != 19000 || loaded.Pool.ApiPort != 19001 {
			t.Fatalf("pool ports = %d/%d, want 19000/19001", loaded.Pool.TunnelPort, loaded.Pool.ApiPort)
		}
	})
}

func TestSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connector.json")
	config := validConfig()

	if err := config.Save(path); err != nil {
		t.Fatalf("Save() = %v, want nil", err)
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() = %v, want nil", err)
	}
	if len(loaded.Target.Models) != 1 || loaded.Target.Models[0] != "llama3.2:1b" {
		t.Fatalf("models = %v, want [llama3.2:1b]", loaded.Target.Models)
	}
	if loaded.Pool.ApiKey != "key" {
		t.Fatalf("pool.key = %q, want %q", loaded.Pool.ApiKey, "key")
	}

	// A second save must replace the file, not append to it.
	if err := config.Save(path); err != nil {
		t.Fatalf("second Save() = %v, want nil", err)
	}
	reloaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("reload after second Save(): %v", err)
	}
	if !reflect.DeepEqual(reloaded, config) {
		t.Fatalf("reloaded config = %+v, want %+v", reloaded, config)
	}
}

func TestSaveWithoutPath(t *testing.T) {
	if err := validConfig().Save(""); err == nil {
		t.Fatal("Save(\"\") = nil, want an error")
	}
}
