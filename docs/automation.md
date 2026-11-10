---
title: Automation and JSON
permalink: /automation/
---

Automation should consume `servd status --json` and `servd up --wait --json`, not human tables or internal runtime files.

## Status object

`status --json` emits a `proxy` object and `sites` array. The proxy always includes `running`, `accepting`, `engine` (`native` or `caddy`), `scheme` (`http` or `https`), `port`, `http_port`, `https_port`, `landing_url`, scalar `tlds`, declared `tlds_fallback`, and `primary_url_pattern`. Effective `fallback_url_patterns` and a live controller `pid` are included when applicable. `port` is the primary serving port: native HTTP or Caddy HTTPS; `http_port` is Caddy's redirect listener in Caddy mode, and `https_port` is always `0` for native. `landing_url` is the proxy's `servd.<effective primary suffix>` site-list URL; there is no proxy `url` alias. Private admin addresses and child process metadata are not public fields.

Each site includes `slug`, `path`, backend `port`, primary `url`, HTTP `direct_url`, `status`, and when relevant `error`, `pid`, runtime `cmd`, `log`, `started_at`, and `uptime_seconds`. Backend `port` and `direct_url` are unchanged by the proxy engine.

Match a registered project by `path`, not a formatted table. A current-directory selection or explicit slug narrows the site array. Site `url` is scalar; `fallback_urls` is an ordered effective array and is omitted when empty. Declared fallback configuration preserves duplicates, while effective fallback arrays deduplicate and exclude the primary. All public URLs and patterns use the live engine, listener ports, bind/hostname snapshot while running, even if next-start settings have changed. When stopped they describe the desired next-start endpoint, not an available service: `running` and `accepting` are both false. HTTP port 80 and HTTPS port 443 are omitted; custom ports and trailing `/` are retained. Retired singular fallback and provider-specific fields are absent.

`running` requires the recorded controller and (for Caddy) its owned child to be alive with matching identities. `accepting` additionally checks the native HTTP listener or both Caddy listeners; it does not assert TLS trust or backend health.

## Wait for readiness

```sh
servd up acme --wait --timeout 45s --json
```

`--wait` polls until a backend accepts connections. The default per-site timeout is 30 seconds; `--timeout` overrides it. Process death or bind timeout exits nonzero and includes the log tail. JSON writes a per-site result array and exits nonzero for any failure. Launch errors remain available until a successful start or `servd down`; corrected path or command configuration recovers automatically. Starting an already running site is a no-op.

## Runtime behavior

Sites run detached in process groups, so they survive CLI and dashboard exit. `down` signals the whole group. The proxy forwards WebSocket upgrades for live reload and HMR. See [Commands and static serving](../commands/) for command resolution and [Proxy ports and hostnames](../proxy-hostnames/) for URL fields.
