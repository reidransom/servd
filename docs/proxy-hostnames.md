---
title: Proxy ports and hostnames
permalink: /proxy-hostnames/
---

The proxy accepts exact configured hostnames and sends every matching request to that site's backend. Start it in the foreground with `servd proxy`, or manage the background proxy with `servd proxy up`, `down`, and `status`.

## Choose a port

With no `config.toml`, the first native background start tries port 80. In an interactive terminal it offers listener-only elevation; accepting runs the listener through `sudo` while the proxy remains the invoking user. Refusing falls back to 8080. Noninteractive starts attempt passwordless elevation and fall back immediately; a port-80 conflict also selects 8080. That fallback is runtime-only and is never saved.

An explicit native `[hostnames] http_port` is strict. A privileged or occupied configured port fails instead of falling back. With a configuration file but no explicit port, the native default is strict 8080.

The native HTTP proxy needs no Caddy executable and remains the default (`[proxy] engine = "native"`). Native `hostnames.https = true` is invalid; native's `https_port` is unused. A running proxy records its actual engine, public ports, bind address, primary/fallback suffixes, and mDNS settings. Shared generated URLs use that launched snapshot, not unapplied edits to `config.toml`. Native registrations still reload normally into the launched hostname family.

To apply listener or hostname changes, edit configuration, then run `servd proxy down` and `servd proxy up` (or stop/start the dashboard proxy row). Stop always targets the recorded worker and leaves app backends running. When stopped, generated URLs describe the desired next-start endpoint, not an available service; without a configuration file they describe preferred port 80 until startup records 80 or 8080. Workers launched by an older version retain their recorded port, but use current bind/hostname settings for display because their state has no historical snapshot.

## Optional Caddy HTTPS

Install Caddy separately and make `caddy` (`caddy.exe` on Windows) available on the PATH used to invoke servd:

```toml
[proxy]
engine = "caddy"

[hostnames]
https = true
http_port = 80
https_port = 443
```

Selecting Caddy alone supplies those HTTPS/port defaults. Explicit `https = false` is invalid. Both ports must be distinct integers from 1 through 65535. Overrides such as `http_port = 18080` and `https_port = 18443` are strict: missing Caddy, occupied ports, insufficient privileges, invalid configuration, or failed verified TLS readiness fail startup without a native/HTTP fallback. Provision low-port access yourself; servd never elevates Caddy or changes executable capabilities.

`servd proxy`, `proxy up`, `proxy status`, and `proxy down` manage a dedicated servd-owned controller and Caddy child, not a shared Caddy service. Success is printed only after both public listeners and CA-verified TLS for every initial exact app/landing name are ready. Caddy proxies directly to HTTP app backends and serves the site-list/QR landing page at `https://servd.<effective-primary>/` (with the configured HTTPS port when nonstandard). HTTP redirects known names to HTTPS; unknown names are not aliases.

The instance's public CA certificate is `<StateDir>/caddy/data/pki/authorities/local/root.crt`. Automatic trust installation is disabled. Use client-local trust, for example `curl --cacert /path/to/root.crt https://demo.localhost/`, or explicitly install that public certificate yourself following the [Linux, macOS, Windows, and browser instructions](../proxy-engines/#manual-client-trust-instructions-not-executed-by-servd). Never copy CA private keys. DNS, LAN exposure, and each client's trust remain separate responsibilities.

To switch engines, edit desired settings, then run `servd proxy down` followed by `servd proxy up`. Status/down keep using the recorded live engine even after edits, and `up` against a live instance reports the down/up instruction instead of hot-switching. App backends are not restarted. The dedicated CA/data survives down/up and engine switches.

Both engines observe registry changes without a proxy restart. Caddy validates and atomically reloads the complete routes and landing page for add/remove/rename and backend-port changes, then verifies local-CA TLS before reporting convergence in the proxy log. An invalid update is logged and retains the last-applied inventory; a corrected registry applies normally. Listener/hostname edits still require down/up. CLI URLs, public JSON, and dashboard footer/open/copy/QR actions share the active endpoint; the dashboard proxy row controls either engine.

Backend allocation excludes both configured next-start and active public listeners: HTTP for native, HTTP plus HTTPS for Caddy. Explicit registration on a reserved listener port fails. When a stopped app's saved backend port is reserved or occupied, `servd up` saves a replacement and resolves its command/`PORT` using that port; live routes follow the registry change. Healthy running apps are not reassigned or restarted because listener settings changed.


## Configure exact names

```toml
[hostnames]
tlds = "localhost"
tlds_fallback = []
enable_mdns = false
```

`tlds` is one nonempty primary suffix; `tlds_fallback` is a list of nonempty suffixes. Multi-label suffixes are valid. Configuration rejects wrong scalar/list types, uppercase values, surrounding whitespace, invalid DNS labels, and complete site names that exceed DNS length limits, including stored worktree prefixes. Errors propagate rather than silently removing an invalid route.

```toml
[hostnames]
tlds = "localhost"
tlds_fallback = ["127.0.0.1.nip.io", "dev.example.com"]
http_port = 8080
```

For `acme`, the primary is `acme.localhost`; the listed suffixes are exact aliases for the same backend. They are not redirects, DNS failover, or URLs servd attempts automatically. Declared fallback order is preserved on save. Effective routes and fallback URL arrays deduplicate repeated suffixes and a suffix equal to the effective primary.

Requests match case-insensitively; a single trailing DNS root dot denotes the same exact hostname. Caddy still requires the TLS SNI and HTTP Host to identify that same route, and certificates use canonical exact names. Other subdomains are not inferred aliases.

The landing page, `servd link`, `servd open`, `servd copy`, status tables, dashboard links, and browser actions use the primary hostname only. Fallback routes work at the active public scheme/port; structured output exposes plural fallback URL fields where applicable. HTTP 80 and HTTPS 443 are omitted from URLs, while custom ports and trailing `/` remain. Public `proxy.port` is the primary serving port (native HTTP or Caddy HTTPS), `proxy.http_port` is Caddy's redirect port in Caddy mode, and `proxy.https_port` is `0` for native. `proxy.landing_url` identifies the site-list page. Site backend `port` and HTTP `direct_url` remain separate; see [Automation and JSON](../automation/).

## Hosts-file ownership

Automatic synchronization and `servd hosts sync` own only primary names in a managed block mapped to loopback. `hosts_mode` defaults to `never`, disabling automatic synchronization but not explicit hosts commands. Set it to `auto` for synchronization when needed, or `always` to enable it unconditionally. Safari can need primary `.localhost` entries in auto mode. Changing the mode does not remove existing entries; inspect them with `servd hosts status` and remove only servd's block with `servd hosts clean`.

Fallback names are your DNS or hosts-file responsibility. They may deliberately resolve elsewhere and servd never writes them to loopback.

## mDNS

`enable_mdns = true` or `servd proxy --enable-mdns` uses `.local` as the effective primary and advertises that primary on the LAN. Explicit fallback routes remain. mDNS does not change backend binding, publish arbitrary fallbacks, or turn on network exposure. macOS and Linux support publishing; Windows reports it as unsupported in `servd doctor`. `lan_ip` chooses the advertised LAN address when set; otherwise servd detects one.

In Caddy mode the servd controller owns these publishers independently of native HTTP serving, including `servd.local` for the generated landing. Only accepted route updates change the published site set, and controller shutdown removes its publishers. Caddy certificates do not supply DNS resolution or publish fallback names.

## Backend request contract

By default, the proxy rewrites `Host` to the backend address so common dev-server host allowlists accept proxied traffic. The original routed host and scheme remain in `X-Forwarded-Host` and `X-Forwarded-Proto`, and the proxy supports WebSocket upgrades. Set `preserve_host = true` on a site only when its backend needs the routed name; then configure that backend to allow every hostname it accepts.

## Migrate old hostname settings

Edit `config.toml` manually, then restart the proxy. Backends do not need to restart or rebind.

| Old setting | Replacement |
| --- | --- |
| `tlds = ["localhost"]` | `tlds = "localhost"` |
| multiple `tlds` entries | first becomes primary; retain deliberate remaining entries in `tlds_fallback` |
| `nip_io` | delete it; add an explicit fallback only if wanted |
| `nip_io_suffix` | delete it; choose it as a primary or fallback deliberately |
| `lan` / `--lan` | `enable_mdns` / `--enable-mdns` |
| no configuration | default `.localhost` primary; no implicit nip.io route |

Removed hostname keys and array-valued `tlds` fail with migration guidance. Legacy `proxy_port` and `hostnames.sync_hosts` remain supported. A legacy `domain_suffix` becomes the primary only when new `hostnames.tlds` is absent; it never creates an implicit fallback. Update scripts for scalar `proxy.tlds`, plural `fallback_urls` and `fallback_url_patterns`, and removed provider-specific fields.

```sh
servd hosts status
servd proxy down
servd proxy up
```
