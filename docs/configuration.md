# Configuration

[English](configuration.md) | [Русский](ru/configuration.md)

Both binaries accept a JSON config path via the `-config` flag:

- Gateway: defaults to `/etc/centaur/gateway.json`.
- Connector: defaults to `/etc/centaur/connector.json`.

Default configuration files live in [`deployment/packaging/config/gateway.json`](../deployment/packaging/config/gateway.json) and [`deployment/packaging/config/connector.json`](../deployment/packaging/config/connector.json); the release archive ships them as `config/gateway.json` and `config/connector.json`, and they are installed into `/etc/centaur`. Container-oriented variants are in [`deployment/docker/config`](../deployment/docker/config) — see [`docker.md`](docker.md). The connector does not need the file to exist at all: it starts console-only and can be configured from the web UI — see [`quickstart.md`](quickstart.md).

## Summary

This combined table gives an overview of both binaries; detailed field types and descriptions follow below.

| Side | Field | Meaning |
| --- | --- | --- |
| gateway | `proxy.address` | Client HTTP proxy listen address |
| gateway | `proxy.responseIdleTimeout` | Idle deadline for reading a tunnel response; Go duration, default `60s` |
| gateway | `metrics.address` | Metrics HTTP server listen address (`GET /metrics`) |
| gateway | `pool.address` | Pool TCP server listen address (connectors establish tunnels here) |
| gateway | `pool.apiAddress` | Pool HTTP API listen address; **no scheme** |
| gateway | `pool.keys` | Connector API keys allowed to register |
| connector | `web.address` | Web control console listen address (`host:port`, no scheme); optional |
| connector | `pool.address` | Gateway host (name or IP, no port) |
| connector | `pool.tunnelPort` | Gateway TCP tunnel port; default `18181` |
| connector | `pool.apiPort` | Gateway pool HTTP API port; default `18182` |
| connector | `pool.key` | Connector API key; must be listed in the Gateway's `pool.keys` |
| connector | `pool.tunnels` | Number of concurrent tunnels to maintain (`> 0`) |
| connector | `target.address` | Local inference backend URL (Ollama or OpenAI-compatible) |
| connector | `target.models` | Models the connector advertises to the Gateway (they are also served by `GET /api/tags` and `GET /v1/models`) |
| connector | `target.responseHeaderTimeout` | How long to wait for the backend's first response byte; Go duration, default `30s` |

## Gateway

```json
{
  "logger":  { "level": "info" },
  "proxy":   { "address": "127.0.0.1:18180", "responseIdleTimeout": "10m" },
  "metrics": { "address": "127.0.0.1:18183" },
  "pool": {
    "address": "127.0.0.1:18181",
    "apiAddress": "127.0.0.1:18182",
    "keys": ["<api-key-1>", "<api-key-2>"]
  }
}
```

| Field | Type | Meaning |
| --- | --- | --- |
| `logger.level` | string | Log level: `debug`, `info`, `warn`, or `error` |
| `proxy.address` | `host:port` | Client HTTP proxy listen address |
| `proxy.responseIdleTimeout` | duration | Idle deadline for reading a tunnel response, as a Go duration string (for example `90s` or `10m`); default `60s`. Raise it above `target.responseHeaderTimeout` for slow non-streaming backends (see Notes) |
| `metrics.address` | `host:port` | Metrics HTTP server listen address; **no scheme**, separate from `proxy.address` |
| `pool.address` | `host:port` | Pool TCP server listen address (connectors establish tunnels here) |
| `pool.apiAddress` | `host:port` | Pool HTTP API listen address (connectors register here); **no scheme** |
| `pool.keys` | `[]string` | Allowed connector API keys |

## Connector

```json
{
  "logger": { "level": "info" },
  "web":    { "address": "127.0.0.1:18184" },
  "pool": {
    "address": "127.0.0.1",
    "tunnelPort": 18181,
    "apiPort": 18182,
    "key": "<api-key>",
    "tunnels": 4
  },
  "target": {
    "address": "http://127.0.0.1:11434",
    "models": ["llama3:8b", "qwen2.5-coder:7b"],
    "responseHeaderTimeout": "5m"
  }
}
```

| Field | Type | Meaning |
| --- | --- | --- |
| `logger.level` | string | Log level: `debug`, `info`, `warn`, or `error` |
| `web.address` | `host:port` | Web control console listen address; **no scheme**. Optional: the `-web` flag overrides it, and when both are empty the console binds `127.0.0.1:18184`. A change applies on the next connector restart |
| `pool.address` | string | Gateway host (name or IP literal, without a port or scheme) |
| `pool.tunnelPort` | int | Gateway TCP tunnel port — the port of the Gateway's `pool.address`. Optional: empty means the default `18181` |
| `pool.apiPort` | int | Gateway pool HTTP API port — the port of the Gateway's `pool.apiAddress`. Optional: empty means the default `18182` |
| `pool.key` | string | Connector API key; must be listed in the Gateway's `pool.keys` |
| `pool.tunnels` | int | Number of tunnels to maintain; must be `> 0` |
| `target.address` | URL | Local inference backend URL: Ollama or an OpenAI-compatible server |
| `target.models` | `[]string` | Models the connector advertises and can serve; the Gateway serves their union via `GET /api/tags` and `GET /v1/models` |
| `target.responseHeaderTimeout` | duration | How long the connector waits for the backend's first response byte, as a Go duration string (for example `5m` or `300s`); default `30s`. Raise it for slow models when clients send `stream:false` (see Notes) |

## Notes

- `pool.*` means different things on each side: the Gateway **listens** on `pool.address`/`pool.apiAddress` (both `host:port`), while the connector **dials** the Gateway using `pool.address` (a bare host) together with `pool.tunnelPort` and `pool.apiPort`.
- The connector builds the tunnel and API addresses itself (`pool.address` plus `pool.tunnelPort`/`pool.apiPort`), so its `pool.address` must be a host without a port or scheme (an IPv6 literal is fine, with or without brackets). The Gateway's `pool.address`/`pool.apiAddress` are listen addresses (`host:port`, no scheme). Both binaries validate this at startup and report an error rather than silently accepting the other side's format: pasting the Gateway's `pool.address` (`host:port`) into the connector is rejected with `pool.address must be a host without a port like 127.0.0.1, got "127.0.0.1:18181" ...` instead of failing later with the client's `invalid port ":18181:18182" after host`.
- The connector's `pool.tunnelPort`/`pool.apiPort` are optional: an empty (or `0`) value means the Gateway's standard ports `18181`/`18182`, the same values the shipped configs use. The console pre-fills them, so normally you only set `pool.address` and `pool.key` (plus `pool.tunnels`).
- The connector's `pool.key` must exactly match one of the Gateway's `pool.keys`. Otherwise, registration returns `403 Forbidden` and the connector retries every second (leaving the pool with zero tunnels).
- `target.models` must match models actually available in the local backend; routing uses the model name in the request body. The Gateway answers the model-list endpoints `GET /api/tags` and `GET /v1/models` from the union of all connectors' `target.models` (see [`api.md`](api.md)).
- The connector also runs a small web control console on `web.address` (loopback by default) for live config editing, start/stop, and status. It is independent of the tunnel configuration: if the config file is missing or incomplete, the connector still starts and serves only the console, and the tunnel client is started from there once the settings are filled in; **Start** stores the form, starts the client and writes the settings back to the config file, so the console alone is enough to create one. See [`systemd.md`](systemd.md) and [`docker.md`](docker.md) for talking to it in each deployment.
- The two timeouts work together. `target.responseHeaderTimeout` (connector) bounds the wait for the backend's first response byte; `proxy.responseIdleTimeout` (gateway) bounds the wait for the connector to produce any byte. With `stream:false` the backend sends nothing until the whole generation is done, so a slow model can make the client receive `502` even though the backend is healthy. Raise both and keep `proxy.responseIdleTimeout` above `target.responseHeaderTimeout` — otherwise the gateway gives up first. The shipped configs use `5m`/`10m` for this reason. Sending requests with `stream:true` is usually the better fix: the backend emits headers immediately and long generations are never cut short.
