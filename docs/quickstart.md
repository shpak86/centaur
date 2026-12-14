# Connector quick start: one binary, no config file

[English](quickstart.md) | [Русский](ru/quickstart.md)

The shortest way to get a connector running on any machine: copy one binary
over, start it, and fill everything in from its web console. No config file, no
`sudo`, no systemd unit, no container — handy for a demo, a one-off test, or a
machine where you only want to try a model. For a permanent deployment use
[`systemd.md`](systemd.md) or [`docker.md`](docker.md) instead.

A connector works together with a Gateway: it dials the Gateway, registers its
tunnels there, and proxies the Gateway's requests to the local inference
backend. A Gateway (and the shared pool key) must therefore already be reachable
in the network. The connector itself only makes outbound connections, so nothing
has to be opened on its side.

## 1. Get the binary

Releases ship a Linux and a macOS archive, each in two flavours (`amd64` and
`arm64`; `uname -m` prints `x86_64`, `arm64`, or `aarch64`):

```sh
VER=vX.Y.Z   # the tag from the releases page
curl -fLO "https://github.com/shpak86/centaur/releases/download/${VER}/centaur-linux-amd64.tar.gz"
tar -xzf centaur-linux-amd64.tar.gz
```

Only `bin/centaur-connector` is needed here; the archive's config files and the
systemd units can stay untouched. On Windows the simplest route is the container
in [`docker.md`](docker.md); or build the binary from the sources with
`go build -o centaur-connector ./cmd/connector`.

## 2. Start it with no configuration file

```sh
./centaur-linux-amd64/bin/centaur-connector -web 127.0.0.1:18184
```

The path given to `-config` may point at a file that does not exist yet — that
is the point of this mode. A missing or invalid configuration is not fatal: the
connector logs

```
{"level":"WARN","msg":"configuration not loaded, starting the web console only","path":"...","error":"..."}
```

and serves *only* the console. `-web` is where the console listens; it defaults
to the loopback `127.0.0.1:18184` and overrides `web.address` from the file.

## 3. Fill the form in the console

Open `http://127.0.0.1:18184/` in a browser — `curl -s
http://127.0.0.1:18184/healthz` answers the liveness probe (`ok`) if you prefer
to check without a browser. The form mirrors `connector.json` field by field:

| Field | Value |
| --- | --- |
| Gateway → **Address** | Gateway host name or IP, no scheme and no port |
| Gateway → **Tunnels** | how many tunnels to keep open; 2–4 is a good start |
| Gateway → **Tunnel port**, **API port** | `18181` and `18182` unless the Gateway uses others |
| Gateway → **Key** | the random value from the Gateway's `pool.keys`, shown as plain text |
| Target → **Address** | the local backend: `http://127.0.0.1:11434` for Ollama |
| Target → **Models** | the models pulled there, one per line; the Gateway routes by them |
| Target → **Response header timeout**, **Log level** | optional, the defaults are fine |
| Console → **Listen address** | which `web.address` to persist for the next start |

Then press **Start**. It is the only action that reads the form: the values in
it are stored, the client dials the Gateway, the Status panel switches to
`running` and the same values are written to `-config` (atomically, mode `0600`,
because the file holds the pool key) — so what runs is also what the file keeps
from that moment on. A `-config` path that cannot be written (a read-only file,
a restricted directory) does not block the start: the console then warns that
the configuration was not saved and the Status panel shows `Unsaved: yes`.

Nothing working? The Log panel at the bottom of the page shows the last 300 JSON
lines the connector wrote, refreshed every two seconds, and the Status panel
keeps the last start error: a `403` from the Gateway there means the key differs
from the one in `pool.keys`.

## 4. Run it again later

Once the file exists and is complete, the very same command also starts the
tunnel client at boot, and the console becomes the place to watch and adjust it:

```sh
./centaur-linux-amd64/bin/centaur-connector \
  -web 127.0.0.1:18184 -config "$HOME/centaur-connector.json"
```

**Stop** in the console, or `Ctrl+C` (`SIGTERM`) to the process, stops the
tunnel client and the console gracefully.

## Keep the console to yourself

The console has no authentication and shows the pool key in clear text, so its
loopback default is what keeps the secret local. `-web 0.0.0.0:18184` (or
`"web": {"address": "0.0.0.0:18184"}` in the file) makes it reachable from the
network: do that only on a trusted segment and behind your own protection,
otherwise anyone who can open the page can read the key and reconfigure the
connector.

## See also

- [`configuration.md`](configuration.md) — every Gateway and connector field;
- [`systemd.md`](systemd.md) — the same connector as a system service;
- [`docker.md`](docker.md) — the same connector in a container;
- [`api.md`](api.md) — the Gateway API that the tunnels serve.
