# Running Centaur with systemd

[English](systemd.md) | [Русский](ru/systemd.md)

The Linux archives ship both services as systemd system units. Each service runs
as the unprivileged system user `centaur` and logs to the journal. Neither needs a
writable path on disk by default; the connector's web control console can
*optionally* persist its configuration to `/etc/centaur` (see [Web control console](#web-control-console)).

## Installation

An unpacked archive has this layout:

```
centaur-linux-amd64/
├── bin/centaur-gateway
├── bin/centaur-connector
├── config/gateway.json
├── config/connector.json
└── systemd/
    ├── centaur-gateway.service
    └── centaur-connector.service
```

Install the files into the standard paths the units expect:

```sh
# service user
sudo groupadd --system centaur
sudo useradd --system --gid centaur --no-create-home \
  --home-dir /nonexistent --shell /usr/sbin/nologin centaur

# files
sudo install -d -m 0750 -o root -g centaur /etc/centaur
sudo install -m 0755 centaur-linux-amd64/bin/* /usr/local/bin/
sudo install -m 0640 -o root -g centaur centaur-linux-amd64/config/*.json /etc/centaur/
sudo install -m 0644 centaur-linux-amd64/systemd/*.service /etc/systemd/system/
sudo ln -sfn /usr/local/bin/centaur-gateway   /usr/local/bin/cntg
sudo ln -sfn /usr/local/bin/centaur-connector /usr/local/bin/cntc

# configuration, then start
sudoedit /etc/centaur/gateway.json     # or connector.json
sudo systemctl daemon-reload
sudo systemctl enable --now centaur-gateway
```

The download-and-verify sequence, including the checksum check, is in the
[README](../README.md#install-from-the-release-linux-systemd).

## Files and permissions

| Path | Mode | Owner |
| --- | --- | --- |
| `/usr/local/bin/centaur-gateway` | `0755` | `root:root` |
| `/usr/local/bin/centaur-connector` | `0755` | `root:root` |
| `/usr/local/bin/cntg` | symlink to `centaur-gateway` | `root:root` |
| `/usr/local/bin/cntc` | symlink to `centaur-connector` | `root:root` |
| `/etc/centaur` | `0750` | `root:centaur` |
| `/etc/centaur/gateway.json` | `0640` | `root:centaur` |
| `/etc/centaur/connector.json` | `0640` | `root:centaur` |
| `/etc/systemd/system/centaur-gateway.service` | `0644` | `root:root` |
| `/etc/systemd/system/centaur-connector.service` | `0644` | `root:root` |

Configurations contain pool keys, hence `0640 root:centaur`: only the service
and root can read them. The units themselves are tracked in the repository under
[`deployment/packaging/systemd`](../deployment/packaging/systemd) and are bundled into the Linux
archives.

## Services

### centaur-gateway.service

- `ExecStart=/usr/local/bin/centaur-gateway -config /etc/centaur/gateway.json`
- starts after `network-online.target`;
- `Restart=on-failure`, `RestartSec=2s`;
- listens on the addresses from the config: `proxy.address`, `pool.address`,
  `pool.apiAddress`, `metrics.address` (loopback by default);
- stops with `SIGTERM`; the Gateway gets up to 10s to finish in-flight
  requests, `TimeoutStopSec=15s`.

### centaur-connector.service

- `ExecStart=/usr/local/bin/centaur-connector -config /etc/centaur/connector.json`
- starts after `network-online.target`;
- `Restart=always`, `RestartSec=5s`: `Serve()` never returns on its own, so any
  exit is worth a restart; invalid configuration still trips the systemd start
  limit and prevents a restart loop;
- only opens outbound connections: TCP tunnels to the Gateway (`pool.address`
  with `pool.tunnelPort`) and HTTP requests to the Gateway pool API
  (`pool.address` with `pool.apiPort`) and `target.address`. No inbound ports are
  needed;
- also listens on `web.address` (loopback `127.0.0.1:18184` by default) for the
  web control console. Reach it over an SSH port-forward (`ssh -L
  18184:127.0.0.1:18184 host`) or bind `web.address` to a LAN address when the
  host is trusted.

Both units are hardened for a process that only speaks the network and writes
to the journal:

```
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ReadWritePaths=/etc/centaur      # connector only; see Web control console
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictAddressFamilies=AF_INET AF_INET6        # + AF_UNIX for the Gateway
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UMask=0027
LimitNOFILE=65536
```

Because of `ProtectHome=yes` and `ProtectSystem=strict`, a binary installed
outside `/usr`, `/etc` or `/boot` (for example under `/home` or `/root`) is not
visible inside the unit. That is why the steps above use `/usr/local/bin`. If the
binaries live elsewhere, point `ExecStart` at that path and check that the
directory is visible to the service.

## Web control console

The connector serves a small web UI (and a JSON API) on `web.address` for editing
the configuration live, starting and stopping the tunnel client, and
reading status and recent log output:

```
GET  /                 the console page
GET  /api/status       runtime snapshot (running, uptime, last error)
GET  /api/logs         recent output, the last 300 lines (?since=<seq>)
GET  /api/config       current configuration
POST /api/config       replace the configuration
POST /api/start        start the tunnel client
POST /api/stop         stop the tunnel client
POST /api/restart      restart it, applying the current configuration (no button
                       in the UI: use it from a script)
POST /api/save         persist the configuration to the file (the console does
                       this when it starts the connector)
GET  /healthz          liveness probe
```

The console comes up even when the config file is missing or invalid: the
connector then serves *only* the console, and you start the tunnel client from
there once the settings are filled in. `-web host:port` overrides `web.address`.
That mode is the config-less quick start in [`quickstart.md`](quickstart.md),
which runs this console straight from a release binary — no unit, no `sudo`.

The **Log** panel at the bottom of the page shows the last 300 lines the
connector wrote — the same JSON lines that go to stdout and journald — refreshed
every two seconds; it is the quickest way to see why a start failed.
`GET /api/logs?since=<seq>` returns the lines written after that sequence
number. The **Status** panel carries the running/stopped badge next to its
heading, together with the uptime, the effective pool ports and the last start
error. **Start** and **Stop** follow that snapshot: Start is greyed out while the
client runs and Stop while it is stopped, so only the action that can change
something is clickable. **Start** is also the only control that reads the form —
there is no separate Apply — so the values in it are stored, started and written
back to `-config` in one step. The icon in the page header switches between the
light
(the default) and the dark palette; the choice is kept in the browser's
`localStorage` (`centaur-theme`), so it is applied before the first paint on the
next visit.
The Gateway **Address** field takes a host only: the ports have their own
fields, so a scheme or a port pasted into it (the Gateway's own `pool.address`,
for example) is trimmed before the value reaches the connector. The pool **Key**
is shown as plain text rather than masked — a truncated paste only fails later
as a `403` from the Gateway — so treat the console as secret-bearing and keep
`web.address` on loopback (its default) or behind your own protection.

`POST /api/save` writes back to `-config`, and the console does that on **Start**.
A write that fails never blocks the start: the connector keeps running with the
form values, the console warns that the configuration was not saved, and the
Status panel shows `Unsaved: yes` until the file is written. Under
`ProtectSystem=strict` the unit already sets `ReadWritePaths=/etc/centaur`, but
`/etc/centaur` is `0750 root:centaur` by default, so the `centaur` user cannot
create files there. To enable saving:

```sh
sudo chmod g+w /etc/centaur      # 0770 root:centaur
```

The saved file is written atomically and ends up owned by `centaur` (mode
`0600`), which still keeps the pool key readable only by the service and root.
Skip this step if you prefer to edit `connector.json` with `sudoedit`: the
console then still starts with your values, it just cannot keep them across a
restart.

## Configuration

The Gateway needs at least `pool.keys`; the connector has to use one of those
keys and know where the Gateway and Ollama live:

```json
{
  "pool": {
    "address": "gateway.lan",
    "tunnelPort": 18181,
    "apiPort": 18182,
    "key": "connector-key",
    "tunnels": 2
  },
  "target": {
    "address": "http://127.0.0.1:11434",
    "models": ["llama3.2:1b"]
  }
}
```

The placeholder key `connector-key` works only if the Gateway has the same key
in `pool.keys`. Otherwise the connector logs an authorization error and the pool
stays empty. See [`configuration.md`](configuration.md) for every field.

## Day-to-day operations

```sh
systemctl status centaur-gateway
journalctl -u centaur-gateway -f
sudo systemctl restart centaur-gateway
sudo systemctl stop centaur-gateway

# the aliases read /etc/centaur/*.json by default
cntg -h
cntc -h
```

Logs are JSON lines; `journalctl -u <unit> -o cat` shows them without the
journald prefix.

## Updating

Unpack the new archive and replace the binaries and the units; the configuration
in `/etc/centaur` is kept:

```sh
sudo systemctl stop centaur-gateway centaur-connector
sudo install -m 0755 centaur-linux-amd64/bin/* /usr/local/bin/
sudo install -m 0644 centaur-linux-amd64/systemd/*.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start centaur-gateway centaur-connector
```

Compare `config/*.json` from the archive with the installed files and merge new
fields by hand: the installed configuration holds the pool keys, so it is never
replaced automatically.

## Uninstalling

```sh
sudo systemctl disable --now centaur-gateway centaur-connector
sudo rm -f /etc/systemd/system/centaur-gateway.service \
           /etc/systemd/system/centaur-connector.service
sudo systemctl daemon-reload
sudo rm -f /usr/local/bin/centaur-gateway /usr/local/bin/centaur-connector \
           /usr/local/bin/cntg /usr/local/bin/cntc
sudo rm -rf /etc/centaur
sudo userdel centaur && sudo groupdel centaur
```

## Troubleshooting

| Symptom | Cause |
| --- | --- |
| `status=203/EXEC` | `ExecStart` points to a missing binary; binaries outside `/usr` require editing the unit |
| `status=226/NAMESPACE` | the binary lives in `/home` or `/root`, which `ProtectHome=yes` hides |
| `status=1` right after start | configuration is missing or invalid, check `journalctl -u <unit>` |
| connector logs `403` | `pool.key` is not listed in the Gateway `pool.keys` |
| console "save to file" fails | `/etc/centaur` is not writable by `centaur` (`chmod g+w /etc/centaur`) |
| requests answer `503` | no tunnel in the pool: connector is down or `pool.tunnels` is too small |
| requests answer `502` | the tunnel died mid-request (network failure without FIN/RST) |

