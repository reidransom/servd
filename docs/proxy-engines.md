---
title: Proxy engine engineering contract
permalink: /proxy-engines/
---

# Proxy engine engineering contract

**Implementation status:** native HTTP remains dependency-free/default. Public
`[proxy] engine = "caddy"` selection, presence-aware HTTPS/listener defaults, and
the dedicated foreground/background Caddy controller are implemented. Startup
validates complete JSON and verifies local-CA TLS for the initial exact inventory
before publishing active state. Recorded controller/child identities govern
status/down independently of desired edits. Shared URL helpers understand HTTPS.
Live registry add/remove/rename and backend-port replacement now reconcile into
complete validated Caddy reloads using the immutable launch snapshot. Rejected
updates retain the last-applied routes/landing and log failure; corrected registry
contents apply normally. CLI URL actions/output and extended public status JSON
share the effective endpoint, including the landing URL and live-over-desired
precedence. Dashboard proxy-row controls use the same lifecycle for both engines;
footer/open/copy/QR retain the live endpoint until an explicit stop/start reloads
desired settings. Caddy QR notices also explain manual client-local CA trust.

## Scope and ownership

- Native HTTP remains the default and requires no Caddy executable. Preserve its
  routing, listener-only elevation, first-run port selection, and unknown-host
  landing page. Do not add native TLS.
- Optional Caddy HTTPS is browser → dedicated Caddy → HTTP app backend. No native
  reverse-proxy listener or forwarding-header workaround is in this path.
- servd still owns registration, backend allocation/processes, name resolution
  policy, and optional mDNS. Caddy is separately installed by the user. Never
  install it, grant capabilities, elevate it, adopt a shared service, or touch
  other Caddy instances. No engine plugin framework, feature gate, HTTP-only Caddy
  mode, public ACME/DNS integration, or new public management/trust command.

## Configuration and listener contract

The ordinary TOML selection is:

```toml
[proxy]
engine = "caddy"

[hostnames]
https = true
http_port = 80
https_port = 443
```

`proxy.engine` is exactly `native` or `caddy`; absent means `native`, while an
explicit empty/unknown value fails validation. There is no executable-path setting:
resolve the separately installed `caddy` (`caddy.exe` on Windows) through the
invoking process's PATH, then retain that resolved path for the owned worker.

| Setting | Native default | Caddy default | Validation |
| --- | --- | --- | --- |
| `hostnames.https` | `false` | `true` | Native `true` fails; Caddy explicit `false` fails. |
| `hostnames.http_port` | `8080` with a config file | `80` | Integer 1–65535, never zero/ephemeral in user settings. |
| `hostnames.https_port` | `443`, unused | `443` | Integer 1–65535; reserve/listen on it only in Caddy mode. |

Select engine-specific defaults **before** applying presence-aware raw hostname
keys. Thus `[proxy] engine = "caddy"` alone selects HTTPS 443 plus HTTP 80; an
explicit `https = false` is not silently overwritten. Save normalized settings,
including the engine and both port fields. Existing legacy `proxy_port` migration
still supplies `http_port` only when that new hostname key is absent; existing
hostname/hosts-mode migrations keep their current precedence. Merely defining an
unused, valid `https_port` does not enable native TLS or reserve that port.

Retain the no-config native policy: try 80, using the existing narrow bind helper
only on a permission failure, then 8080 as the existing first-run fallback. With a
config file native uses its strict configured/default 8080 policy. Caddy always
uses its two requested ports strictly, must use distinct HTTP/HTTPS ports, and
fails on conflicts or insufficient permission. No alternative port, native engine,
or HTTP-only success is substituted. Do not print startup success before ready.

Both public listeners honor the existing `bind_host` and exposure semantics; do
not hard-code loopback or add a restrictive public bind in generated product
configuration. Backend upstreams retain the existing
`net.JoinHostPort(bind_host, backend_port)` addressing rule. Public listeners and
backend ports are distinct: allocation excludes both desired and live public
ports (native HTTP only; Caddy HTTP and HTTPS). Healthy running apps are never
reassigned/restarted just because settings changed. A conflicting stopped app's
saved port uses the existing replacement/allocation path.

Registration (including explicit backend ports) and stopped-app startup take one
reservation inventory per operation: supplied settings, configured next-start
settings, and the live recorded endpoint. Native reserves only HTTP; Caddy reserves
HTTP and HTTPS. Legacy live native state reserves its recorded port. Dead state
does not reserve old listeners. Port scanning uses this inventory without repeated
settings/state loads. An already-live app remains untouched even when a desired
listener edit conflicts with its running backend port.

## Active runtime and public interfaces

Extend the internal `__proxy` state entry with an optional `proxy` object. Existing
`pid`, `pgid`, `identity`, `started_at`, `log`, and process-identity safeguards remain
those of the **servd control worker**. The internal object has these JSON keys:

```json
{
  "engine": "caddy",
  "scheme": "https",
  "bind_host": "127.0.0.1",
  "http_port": 80,
  "https_port": 443,
  "tlds": "localhost",
  "tlds_fallback": [],
  "enable_mdns": false,
  "lan_ip": "",
  "caddy": {
    "pid": 12345,
    "identity": 123456,
    "admin_address": "127.0.0.1:54321"
  }
}
```

- Native records use `engine: native`, `scheme: http`, `https_port: 0`, and no
  `caddy` object. Caddy records use `scheme: https` and both actual ports. All
  populated records must be internally consistent; do not guess an engine from a
  port or silently reinterpret malformed new state.
- The existing state entry `port` is the primary public serving port: native HTTP
  or Caddy HTTPS. It is not a backend port or Caddy's redirect port.
- Store hostname settings as launched (`tlds` remains the declared primary;
  `enable_mdns` still selects effective `.local`). Copy fallback slices. This
  freezes the launched route family as well as engine, bind, scheme, and ports;
  editing next-start settings cannot generate URLs for unapplied hostnames.
- A live legacy entry with no `proxy` object means native HTTP at its recorded
  `port`; preserve existing process identity and use current bind/hostname settings
  because legacy state cannot supply a historical snapshot. Dead entries never
  override desired settings. No persisted-state migration rewrites a live PID.
- The shared `EffectiveSettings` path overlays the live snapshot on desired
  settings for status/URLs. Keep desired settings separately for the next start:
  never feed an effective dashboard snapshot back into startup after stopping.
- Without a live entry, URLs describe the desired next-start endpoint, not a claim
  of availability. Native no-config URLs use preferred port 80 until startup
  records 80 or 8080. Stopped Caddy URLs may therefore be HTTPS even if Caddy is
  unavailable; status must still say stopped.

The public `status --json` proxy object retains its existing fields and adds
**always-present** `engine`, `scheme`, `http_port`, `https_port`, and `landing_url`.
`https_port` is `0` for native. Existing proxy `port` now explicitly means the
primary public serving port: HTTP in native, HTTPS in Caddy. This is a documented
semantic extension, not an HTTP port mislabeled as HTTPS. When running these
fields and primary/fallback patterns use the live snapshot; when stopped they use
desired settings. `running` requires the recorded control process (and owned
Caddy child in Caddy mode) to be alive with matching identities. `accepting` is
false when not running; otherwise it checks the applicable public TCP listeners
(native HTTP; both Caddy listeners). It does not assert browser trust or app
health. Do not expose private admin addresses or child identity in public JSON.

Site JSON `port` remains the backend port and `direct_url` remains the existing
HTTP backend URL. Site `url`, fallback URLs, command `link`/`open`/`copy`, add/start
output, dashboard footer/actions, and QR payloads share the effective public
endpoint. Omit 80 for HTTP and 443 for HTTPS, retain custom ports and trailing `/`.
The native proxy-row landing URL remains the existing `servd.<effective primary>`
HTTP URL; Caddy uses its HTTPS equivalent. Native unknown-host behavior and any
existing native app route of that name are unchanged.

## Dedicated Caddy control plane

Use one servd worker plus its owned `caddy run --config <candidate.json>` child,
not `caddy start`, a service manager, or a native HTTP routing worker. The worker
owns registry observation, generated configuration, readiness, mDNS, child wait,
and cleanup. Foreground mode runs the same controller in the invoking process;
background mode uses the hidden worker and existing readiness conventions. Pass
an immutable launch settings snapshot to the worker, not a later re-read of
mutable desired settings. A private `caddy/runtime.json` under the state directory
is the launch snapshot; it is not a second user configuration API.

All paths are under the existing XDG-aware `config.StateDir()` on every platform:

| Path below state directory | Ownership |
| --- | --- |
| `caddy/config.json` | Last successfully applied generated Caddy JSON; not user-editable. |
| `caddy/candidate.json` | Private complete candidate, replaced/removed per apply. |
| `caddy/runtime.json` | Normalized immutable launch settings for the control worker. |
| `caddy/data/` | Persistent Caddy filesystem storage, including the dedicated CA. |
| `caddy/config-home/` | Dedicated child `XDG_CONFIG_HOME`, not the user's Caddy directory. |
| `caddy/data-home/` | Dedicated child `XDG_DATA_HOME`, not the user's Caddy directory. |
| `logs/__proxy.log` | Existing proxy log; includes controller and Caddy diagnostics. |

Use owner-private state/Caddy files and directories (0600/0700 where supported;
normal user access controls on Windows). The explicit JSON
`storage: {"module":"file_system","root":"<state>/caddy/data"}` fixes the CA
location independently of Caddy's platform/XDG defaults. Never erase this storage
on ordinary down/up or an engine switch; deleting it loses the trusted CA. Set
`admin.config.persist: false` and never use `--resume`: servd's last-applied JSON
is authoritative, not Caddy autosave or unrelated environment defaults.

The admin transport is **HTTP on numeric IPv4 loopback `127.0.0.1:<allocated high
port>`**, on all platforms. Select an unused ephemeral port with a temporary
loopback listener; close that reservation immediately before Caddy starts. The
release/bind race is a strict startup failure, not permission to adopt/reconfigure
whatever wins the port. Use explicit `admin.listen`, `enforce_origin: true`, and
`origins: ["127.0.0.1:<port>"]`. Every control request supplies
`Origin: http://127.0.0.1:<port>` and the matching Host. Disable HTTP proxy use in
this local control client. No fixed 2019 endpoint, public admin binding, Unix-only
socket requirement, or user-configurable external admin address.

This is network-private, not authentication against hostile processes on the
same machine: local users able to reach loopback are within the trust boundary.
Before touching a persisted admin address or signaling a child, check its recorded
process identity. Startup must observe its own child still alive, not accept a
random successful TCP dial as proof. Serialize lifecycle ownership with the
existing file-lock machinery; keep state-file mutations short, not across child
startup/network waits. Only the owning worker applies registry updates.

Apply a **complete native JSON document**, not piecemeal API patches:

1. Build/validate the entire route inventory and landing content against the
   immutable live settings. Write the private candidate atomically.
2. Run the same resolved executable's `caddy validate --config <candidate.json>`
   with the same isolated child environment/storage and trust-disabled config.
3. For startup, run that candidate in the owned child. For reload, POST its JSON
   to the owned `/load` endpoint with `Content-Type: application/json` and the
   required Origin. A non-2xx response is a reported failure; Caddy's rejected
   load retains the working configuration.
4. Startup readiness requires owned child/process identity, admin availability,
   both public listeners, and verified local TLS for the exact initial name
   inventory using only this instance's CA. Use a bounded readiness wait (five
   seconds, matching the existing worker contract), not an additional retry
   subsystem. Probe a concrete local dial target for wildcard binds; keep the
   configured public bind unchanged. Only then publish runtime state/success.
5. Certificate management is asynchronous even after `/load` returns 200. For an
   update adding names, complete the same verified TLS readiness check for those
   names before declaring convergence. If it fails, restore the last-applied JSON
   through `/load`, retain/report the failure, and do not promote the candidate.
   If restoration itself fails, explicitly report degraded serving; never claim
   the prior route set is still live without observing it.
6. Promote `config.json` only after success; retain the previous in-memory applied
   document for rollback. Log rejected registry/config versions through existing
   error presentation, keeping the previous working routes and landing together.
   A corrected registry is applied normally. Do not restart app backends.

The running Caddy worker observes `sites.toml` once per second, comparing complete
file contents so atomic replacement, removal, and same-timestamp corrections are
observed. It logs a rejected version once rather than revalidating it continuously;
observed bytes are not successful convergence. Only a validated, loaded,
CA-verified candidate promotes both the applied route inventory and persisted
JSON. A registry deletion is an empty inventory, retaining the generated landing.
Desired configuration edits never change a launched worker's hostname family,
engine, bind address, or public listeners.

Caddy's control worker also owns primary mDNS publishers without starting a native
HTTP server. Accepted reloads update the published site set and landing name;
rejections leave that set unchanged. Address-change republishing uses the latest
accepted inventory. Explicit fallbacks remain the user's resolution responsibility,
and publisher shutdown belongs to the controller, not app processes.

Stop targets the recorded worker/child, regardless of desired engine edits. Use
the owned admin `POST /stop` for graceful cross-platform Caddy shutdown; wait for
the child, then stop/reap the control worker and clear its runtime entry. On
startup failure clean up all processes/listeners from that attempt. On Unix the
child remains in the worker's owned process group as a termination backstop; on
Windows explicitly terminate/wait for the owned child if graceful stop fails.
Never search process names, kill unrelated PIDs, or invoke default `caddy stop`.
Unexpected child exit makes the controller fail/exit, rather than advertise live
HTTPS. Proxy stop leaves every app backend alone.

## Exact routing, TLS, redirects, and generated landing

Generate Caddy native JSON using the existing `Settings.RouteHostnames` inventory:
exact primary and effective fallback names, including nested worktree prefixes.
Retain validation, owner collision checks, fallback declaration order, and
deduplication. No wildcards, wildcard certificates, inferred fallback names, or
on-demand certificate issuance. Disable automatic HTTPS augmentation on both HTTP
servers (`automatic_https: {"disable": true}`), explicitly configure the HTTPS
server's `tls_connection_policies`, and explicitly list the deduplicated names in
`apps.tls.certificates.automate` plus an automation policy whose **only issuer** is
`{"module":"internal","ca":"local"}`. This disables implicit redirect/issuer
choices, not TLS or certificate renewal. All names, even publicly shaped fallbacks,
use that internal issuer. Do not enable Tailscale certificate retrieval or ACME.

Set `apps.pki.certificate_authorities.local.install_trust: false` in every normal
candidate, including validation/start/reload. No trust prompt or subprocess is
part of startup. Use ordinary Caddy certificate storage/renewal, not a servd CA.

For each exact app-host route use Caddy `reverse_proxy` with a direct HTTP upstream
at the existing backend address. Set upstream request headers explicitly:

- `Host`: backend `host:port` by default; `{http.request.hostport}` when
  `preserve_host = true`, retaining the routed authority/custom public port.
- `X-Forwarded-Host`: `{http.request.hostport}` (the original routed authority).
- `X-Forwarded-Proto`: literal `https`, not an inbound forwarded value.
- Let Caddy produce `X-Forwarded-For` from the actual peer with no trusted-proxy
  configuration; untrusted inbound forwarded headers cannot assert a different
  client-facing scheme. Retain Caddy's normal WebSocket upgrade handling.

Use an explicit HTTP server on the configured HTTP port: match the same exact app
and landing names, then return **308** to the same hostname/path/query on the
configured HTTPS port, omitting `:443`. Construct Location with the portless
`{http.request.host}`, not arbitrary inbound Host interpolation including its old
HTTP port. Unknown HTTP hosts return **404**, not an open redirect.

Render the existing site-list/embedded-PNG-QR HTML with effective HTTPS site URLs,
HTML escaping, sorting, empty-registry text, and existing network/DNS caveats. Put
that generated content directly in Caddy's `static_response` with
`Content-Type: text/html; charset=utf-8` at exactly
`servd.<effective primary suffix>`; do not run an HTTP server to render it per
request, publish a file tree, or add fallback landing aliases. Include its exact
name in certificate automation, redirects, and optional primary mDNS publication.
Fail a Caddy candidate if **any** app primary/fallback name collides with that
landing hostname; never silently steal the app route. Native collision/landing
behavior is unchanged. The final HTTPS catch-all returns 404; an unknown SNI may
fail TLS before receiving HTTP, and need not receive a certificate. TLS Host
mismatches must never become an alias for a registered app.

### Implemented generator boundary

`proxy.GenerateCaddyConfig(settings, sites, CaddyConfigOptions)` produces the
complete native JSON document without starting listeners or requiring the Caddy
Go module. Settings supply the frozen hostname inventory, HTTP port, and bind
host; normalized controller options supply the HTTPS port, private admin address,
and absolute persistent storage root. These options are not another public TOML
API. The controller runs the resolved executable's `caddy validate` before
starting or loading the document.

Generation rejects invalid hostname inventories, ambiguous owners (including any
landing collision), invalid listener/admin/storage endpoints, and backend ports
that would loop into a Caddy listener. App and landing HTTPS routes also require
matching TLS SNI and HTTP Host, so a valid certificate for one registered site
cannot front another site's route. Unknown/mismatched HTTPS Hosts fall through
to the explicit 404 response. HTTP redirects match only the exact inventory.

Native and Caddy use one landing renderer for site sorting order, escaped links,
PNG QR codes, empty-registry text, and network caveats. The native caller retains
its HTTP URLs and unknown-host behavior; Caddy embeds the rendered HTTPS HTML
directly in its configuration. No native listener or renderer endpoint is needed.

## Manual client trust (instructions, not executed by servd)

The public root certificate is always
`<StateDir>/caddy/data/pki/authorities/local/root.crt`, by default
`~/.local/state/servd/caddy/data/pki/authorities/local/root.crt`, including on
platforms where a standalone Caddy normally chooses a different data directory.
Trust **that instance's public root only**. Never distribute `root.key`,
`intermediate.key`, or the whole data directory. Changing/deleting the data root
requires trusting its replacement public CA separately.

A user can avoid system changes entirely with `curl --cacert /path/to/root.crt
https://demo.localhost/`, or a client-specific CA pool. To install trust manually,
copy the public certificate to the relevant client, verify its fingerprint out of
band, and use the platform's own explicit procedure, for example:

- Arch/Fedora with p11-kit: `trust anchor /path/to/root.crt` (user-provided
  privilege if required by that machine's policy).
- Debian/Ubuntu: copy it with user-authorized privileges to
  `/usr/local/share/ca-certificates/servd-caddy.crt`, then run
  `sudo update-ca-certificates`.
- macOS: `security add-trusted-cert -r trustRoot -k
  "$HOME/Library/Keychains/login.keychain-db" /path/to/root.crt`; alternatively
  import into Keychain Access and explicitly enable trust for SSL.
- Windows user store: `certutil -user -addstore Root C:\path\to\root.crt`.
- Firefox or other applications with separate stores: import the public root as
  an authority allowed to identify websites. Do not assume OS trust covers every
  browser/client. Mobile clients require their own certificate installation and,
  where applicable, explicit full-trust enablement.

These are user-run examples, not an installer or a new servd command. They were
not executed by the prototype. TLS trust does not provide DNS or network access:
localhost points to the client device; LAN/mobile use still requires suitable
names, resolution, listener exposure, and independent client trust.

## Deliberate engine switch

1. Edit desired `config.toml` to the next engine and its valid hostname/listener
   settings. The running engine, URLs, and registry observer remain on the live
   snapshot; no hot switch occurs.
2. Run `servd proxy down` (or stop the proxy row in the dashboard). This always
   targets the recorded live instance. App backends continue running.
3. Run `servd proxy up` (or start that row). Reload desired settings afresh and
   start the selected engine. A failed new start leaves the proxy stopped, with
   an actionable error, not the old/native engine silently restarted.

`proxy up` against an existing live instance is idempotent: report that actual
engine/endpoint and, when desired settings differ, explain the down/up workflow.
Do not apply desired engine/listener/hostname edits through a registry reload.
Foreground `servd proxy` obeys the same engine selection and ownership checks;
stop it before starting another owned instance.

## Verification boundaries and observed prototype

Ordinary `go test ./...` must never resolve/run Caddy. Configuration/state/native
unit tests cover defaults, validation, legacy-state interpretation, active versus
desired precedence, allocation, failed-state transitions, and URL semantics.
Generator tests assert invalid inventory/collision/endpoint rejection, not JSON
snapshots or source spelling. Lifecycle/reconciliation tests assert retained
serving behavior and process targeting, not mock invocation counts.

The separate explicit functional entry point will be
`go run ./scripts/verify-caddy --caddy /absolute/path/to/caddy` (PATH lookup when the
argument is omitted). It must fail if Caddy is absent; no build tags, environment
opt-in, skipped success, or product sandbox mode. Task08 owns this permanent
runner and consolidated acceptance. Task07 observed the built dashboard in a real
PTY for both engines: explicit row-controlled native → Caddy → native switches,
unchanged managed backend PID/content, live URLs across desired edits, decoded
OSC 52 and rendered QR payloads matching CLI URLs, and captured opener requests.
Missing Caddy, occupied HTTPS, and rejected registry updates were visible on the
dashboard without a downgrade or false running state. Browser-open requests were
captured; no browser, system services/trust/DNS/hosts changes were involved.

A removed local-only prototype on 2026-11-10 used installed Caddy **v2.11.4** at
`/home/reid/.local/share/mise/installs/caddy/2.11.4/caddy`, private temporary storage,
an independent echo backend, high HTTP/HTTPS/admin ports, and explicit loopback
dialing with correct TLS ServerName. It observed:

- `caddy validate --config <candidate.json>` exit 0; `caddy run --config ...`
  started only the dedicated process. Its log explicitly said root trust-store
  installation was disabled.
- Python's verifying SSL context, loaded only with this root, completed HTTPS for
  `demo.localhost`, `auth.demo.localhost`, a publicly shaped fallback
  `demo.dev.example.invalid`, and `servd.localhost`. Each peer certificate had the
  exact DNS SAN and issuer `Caddy Local Authority - ECC Intermediate`.
- The app observed its backend address as Host, the original public authority as
  X-Forwarded-Host, and `https` despite spoofed forwarded headers. Caddy directly
  served generated HTML for the landing name; no native servd process was run.
- HTTP returned 308 with the explicit HTTPS port and intact path/query. Unknown
  HTTP Host over a known verified TLS connection returned 404; unknown SNI failed
  the TLS handshake.
- Admin access without Origin or with a foreign Origin returned 403. The matching
  Origin permitted `/config/`, `/load`, and `/stop`. A validated complete reload
  added `preserve.localhost`; verified HTTPS then reached the backend preserving
  its public Host. An unknown-handler `/load` returned 400 and both previous
  routes continued returning 200.
- Owned `/stop` returned 200 and Caddy exited 0 while the backend still returned
  200. The backend was then shut down, all four listeners closed, and the entire
  temporary directory/configuration/CA/log was removed.

Limitations of that earlier prototype: it proved the Caddy JSON/admin/internal-
issuer/client-local-trust mechanism on Linux, not the then-unimplemented servd
lifecycle, standard privileged ports, browser/OS trust, or macOS/Windows execution.
The prototype required an explicit matching admin Origin and deduplicated TLS
subjects; an initial candidate with duplicate subjects correctly failed validation
before the corrected candidate succeeded. No system/browser trust installation,
public CA, DNS lookup for route names, or existing Caddy service was used.

### Production generator verification

On 2026-11-10 a removed throwaway Go driver called `GenerateCaddyConfig` and ran
the same Caddy v2.11.4 executable against its output (`validate`: exit 0, `Valid
configuration`). With only Caddy and two distinguishable local HTTP backends:

- Client-specific root trust and explicit loopback dialing verified all seven
  exact certificates: primary `demo.localhost`, nested `auth.demo.localhost`,
  each site's `dev.example.invalid` and `127.0.0.1.nip.io` fallbacks, and
  `servd.localhost`. Every leaf had only its requested exact DNS SAN and the
  Caddy local intermediate issuer.
- Both backend Host policies, original-authority XFH, literal HTTPS XFP, and
  peer-derived XFF survived spoofed inbound forwarded headers. Both backends
  completed real WebSocket upgrades and two bidirectional message exchanges.
- Every known HTTP name returned 308 preserving escaped path/query and the
  custom HTTPS port. Unknown HTTP/HTTPS Hosts and cross-site SNI/Host fronting
  returned 404 without reaching a backend; unknown SNI failed TLS.
- Caddy directly served the shared landing HTML and valid embedded PNG QR images
  matching the expected HTTPS payloads. Landing-name collisions failed
  generation; a complete empty-registry reload served the existing empty text.
- The log confirmed automatic trust installation was disabled. Owned shutdown
  exited 0 and closed both public listeners and admin; both backends remained
  reachable before their independent teardown. Temporary CA/config/logs were
  removed. No native proxy, DNS/hosts/trust edits, or existing-service changes
  were involved.

Focused rejection tests, `go test ./...`, and the explicit native CLI lifecycle
smoke passed for the generator task. The lifecycle task adds production servd
Caddy execution separately. Neither proves privileged ports, live mDNS, or
macOS/Windows execution. The ordinary suite has no Caddy executable prerequisite.

### Production lifecycle verification

On 2026-11-10, `go test ./...` passed with no Caddy prerequisite; the focused
configuration/runtime/controller tests cover engine defaults and persistence,
contradictory settings, recorded-child identity, dead-child liveness, strict
missing-executable startup, both-listener acceptance, and refusing to stop an
unproven admin service after a startup bind race. Windows amd64 cross-compilation
passed with `GOOS=windows GOARCH=amd64 go build ./cmd/servd`; Windows execution
was not exercised.

A built Linux CLI used Caddy v2.11.4 from its separately installed PATH directory,
temporary XDG state, high HTTP/HTTPS ports, private administration, and only that
instance's CA in a verifying client:

- Background and foreground starts served verified TLS for `demo.localhost`,
  `demo.dev.example.invalid`, and `servd.localhost`. Backend observations proved
  direct backend Host rewriting, original-authority XFH, and HTTPS XFP despite a
  spoofed HTTP forwarding header. No native data-plane listener was started.
- Status named the recorded Caddy engine/HTTPS port. Editing desired settings to
  native did not change the live endpoint; running `up` explained down/up.
  Down/up switched to native HTTP without changing the managed backend PID
  **214009** or its response content. Native also started with no Caddy on PATH.
- An independent local HTTP service survived proxy shutdown and engine switches.
  Missing Caddy and an occupied requested HTTPS port returned nonzero, left no
  proxy state or owned listeners, and did not displace the occupied service.
  Killing the owned Caddy child made the controller exit and status say stopped.
- Concurrent `proxy up` invocations produced one owned worker/child: one reported
  startup and the other the already-running endpoint. A competing foreground
  start failed without announcing success. Owned down stopped foreground and
  background instances; the foreground command exited zero after graceful stop.
- Admin requests without Origin returned 403. Runtime/config/log files were
  0600 and state/Caddy/data directories 0700. Caddy logged that root certificate
  trust-store installation was disabled. The CA survived ordinary down/up and
  engine switches.
- A removed explicit real-Caddy test exercised the production full-JSON
  validation/start/apply path. Adding `auth.next.localhost` completed CA-verified
  TLS; landing collisions and rejected unknown-module JSON left the previously
  applied routes serving. This does not claim the task05 registry observer exists.

All verification processes, temporary configurations, CA storage, probe source,
and built artifacts were removed; all test-owned listeners closed. No existing
Caddy service, DNS/hosts file, system/browser trust, or executable privilege was
changed. Live Caddy registry reconciliation/backend allocation, extended public
JSON, complete TUI integration, privileged ports, live mDNS, and macOS/Windows
runtime verification remain outside this task's evidence.

Caddy references: [administration API](https://caddyserver.com/docs/api),
[local HTTPS and disabling trust installation](https://caddyserver.com/docs/automatic-https#local-https),
[command-line validation](https://caddyserver.com/docs/command-line#caddy-validate).
