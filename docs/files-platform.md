---
title: Files and platform behavior
permalink: /files-platform/
---

## Public files

- `~/.config/servd/config.toml` — settings such as `bind_host`, port range, `[proxy] engine`, and `[hostnames]`.
- `~/.config/servd/sites.toml` — registered projects and explicit commands.
- `<project>/project.toml` under `[servd]` or `<project>/.servd.toml` — [repository command](../commands/#choose-a-command) at the registered root.
- `~/.local/state/servd/state.json` — internal latest runtime attempts.
- `~/.local/state/servd/logs/<slug>.log` — site output.
- `~/.local/state/servd/logs/__proxy.log` — controller/native/Caddy diagnostics.
- `<StateDir>/caddy/runtime.json` — private immutable Caddy worker launch snapshot.
- `<StateDir>/caddy/config.json` — last successfully applied complete generated Caddy JSON; not user-editable. `candidate.json` exists only while validating/applying.
- `<StateDir>/caddy/data/` — persistent dedicated certificate storage. The public CA is `pki/authorities/local/root.crt` beneath it; never distribute private keys or delete this directory during ordinary down/up.
- `<StateDir>/caddy/config-home/` and `data-home/` — isolated child XDG directories, never the user's standalone Caddy configuration.

XDG environment variables select their platform-specific locations. Edit settings, registry, and repository command deliberately. Do not make `state.json` a public integration contract; use [Automation and JSON](../automation/) instead. Legacy `enabled` site and `default_enabled` setting keys are ignored and may be deleted.

## Platform notes

mDNS publishing is available on macOS and Linux; Windows reports it unsupported in `servd doctor`. Hosts-file synchronization needs elevation and uses `/etc/hosts` on macOS/Linux or `%SystemRoot%\System32\drivers\etc\hosts` on Windows. `doctor` checks settings, ports, primary resolution, and configured fallback names; fallback-resolution failures are advisory and may resolve remotely.

Commands run from the registered root through `sh` on macOS/Linux and `cmd.exe` on Windows. POSIX quoting, expansion, and operators are not portable to Windows.

Caddy is an optional, separately installed PATH executable. servd starts only its own `caddy run` child, with a private high-port IPv4 loopback admin endpoint and mandatory Origin checking; no default port 2019, shared service, or system trust configuration is used. State/Caddy directories and generated files are owner-private where supported. Shutdown uses the recorded child's identity and owned admin `/stop`, with owned process termination as a fallback (including Windows); app backends are left alone. See [HTTPS selection and manual trust](../proxy-hostnames/#optional-caddy-https). Windows build validation does not imply Windows runtime verification.
