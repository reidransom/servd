---
title: Automation and JSON
permalink: /automation/
---

Use `servd status --json` and `servd up --wait --json` for scripts. Add `--single` to get one JSON object for a single preview. Without it, `up` returns an array and `status` returns a `proxy` object and a `sites` array, even for one site.

## Preview one project

Start in a checkout with a [repository command](../commands/#choose-a-command) under `[servd]` in `project.toml` or at the top level of `.servd.toml`. Check whether the site is already running.

```sh
servd status --json --single
```

On a fresh checkout, the command exits successfully without registering anything.

```json
{"running": false, "path": "/home/me/acme", "status": "unregistered"}
```

Use `--ensure` to register the directory if needed and `--wait` to wait for the backend to accept connections.

```sh
servd up --ensure --wait --json --single
```

When this command returns a Caddy HTTPS URL, it waits for Caddy to apply the hostname and current backend port and verify TLS. Both readiness checks share the same `--timeout`.

Repeated calls reuse the registration and any running process. You can also pass one directory path to `--ensure`. A new registration requires a valid repository command. Without `--ensure`, `up` requires an existing registration.

Read `running` and `url` from the result. Both `up` and `status` use the same fields in single-site mode.

- A running site has `"running": true` and a `url`. When the proxy is running and accepting connections, `url` equals `proxy_url`. Otherwise it equals `direct_url`, such as `http://127.0.0.1:4001/`.
- A registered site includes `slug`, `path`, backend `port`, `proxy_url`, `direct_url`, `status`, and `log`. Runtime fields such as `pid`, `cmd`, `started_at`, and `uptime_seconds` appear when available.
- For `starting`, `stopped`, `error`, or `unregistered`, `running` is false and `url` is absent. `status --json --single` exits successfully for these states. A failed start or readiness check sets `status` to `error`, includes an `error` message, and makes `up` exit nonzero.

`--single` requires `--json` and accepts at most one target. Use a registered slug or path, or omit the target inside a configured project. Only an implicit current-directory check can return `unregistered`. Invalid arguments and unknown explicit targets exit nonzero and may produce no JSON. Neither `--single` nor `--ensure` accepts `--all`.

## Status object

`status --json` emits a `proxy` object and `sites` array. The proxy always includes `running`, `accepting`, `engine` (`native` or `caddy`), `scheme` (`http` or `https`), `port`, `http_port`, `https_port`, `landing_url`, scalar `tlds`, declared `tlds_fallback`, and `primary_url_pattern`. Effective `fallback_url_patterns` and a live controller `pid` are included when applicable. `port` is the primary serving port: native HTTP or Caddy HTTPS; `http_port` is Caddy's redirect listener in Caddy mode, and `https_port` is always `0` for native. `landing_url` is the proxy's `servd.<effective primary suffix>` site-list URL; there is no proxy `url` alias. Private admin addresses and child process metadata are not public fields.

Each site includes `slug`, `path`, backend `port`, primary `url`, HTTP `direct_url`, `status`, and when relevant `error`, `pid`, runtime `cmd`, `log`, `started_at`, and `uptime_seconds`. Backend `port` and `direct_url` are unchanged by the proxy engine.

Match a registered project by `path`, not a formatted table. A current-directory selection or explicit slug narrows the site array. Site `url` is scalar; `fallback_urls` is an ordered effective array and is omitted when empty. Declared fallback configuration preserves duplicates, while effective fallback arrays deduplicate and exclude the primary. All public URLs and patterns use the live engine, listener ports, bind/hostname snapshot while running, even if next-start settings have changed. When stopped they describe the desired next-start endpoint, not an available service: `running` and `accepting` are both false. HTTP port 80 and HTTPS port 443 are omitted; custom ports and trailing `/` are retained. Retired singular fallback and provider-specific fields are absent.

`running` requires the recorded controller and (for Caddy) its owned child to be alive with matching identities. `accepting` additionally checks the native HTTP listener or both Caddy listeners; it does not assert TLS trust or backend health.

## Wait for readiness

```sh
servd up acme --wait --timeout 45s --json
```

`--wait` polls until a backend accepts connections. The default per-site timeout is 30 seconds. Use `--timeout` to override it. Process death or bind timeout exits nonzero and includes the log tail. Without `--single`, `--json` writes a per-site result array. Any failure makes `up` exit nonzero. Launch errors remain available until a successful start or `servd down`. Corrected path or command configuration recovers automatically. Starting an already running site is a no-op.

## Runtime behavior

Sites run detached in process groups, so they survive CLI and dashboard exit. `down` signals the whole group. The proxy forwards WebSocket upgrades for live reload and HMR. See [Commands and static serving](../commands/) for command resolution and [Proxy ports and hostnames](../proxy-hostnames/) for URL fields.
