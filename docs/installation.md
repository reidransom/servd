---
title: Installation
permalink: /installation/
---

Choose one installation method. Confirm the exact installed build afterwards with `servd version`.

## Homebrew

macOS and Linux:

```sh
brew install reidransom/tap/servd
```

## Scoop

Windows:

```powershell
scoop bucket add reidransom https://github.com/reidransom/scoop-bucket
scoop install reidransom/servd
```

## mise

With [mise](https://mise.jdx.dev/getting-started.html) installed and activated, install servd globally using the [GitHub backend](https://mise.jdx.dev/dev-tools/backends/github.html):

```sh
mise use -g github:reidransom/servd@latest
```

## Release archive

Download the archive for your operating system and architecture and `checksums.txt` from the [latest GitHub release](https://github.com/reidransom/servd/releases/latest). macOS and Linux releases use `.tar.gz`; Windows releases use `.zip`.

Verify the downloaded archive against its matching entry in `checksums.txt` before extraction:

```sh
# macOS or Linux
shasum -a 256 servd_Darwin_arm64.tar.gz
```

```powershell
# Windows
Get-FileHash .\servd_Windows_x86_64.zip -Algorithm SHA256
```

The archive contains `servd` (`servd.exe` on Windows), `README.md`, and `LICENSE`.

## Go install

Use Go 1.25.4, the version declared in [`go.mod`](https://github.com/reidransom/servd/blob/main/go.mod), or a newer version:

```sh
go install github.com/reidransom/servd/cmd/servd@latest
```

## Optional Caddy HTTPS

Native HTTP is the default and requires only servd. For HTTPS, install
[Caddy](https://caddyserver.com/docs/install) separately and ensure `caddy`
(`caddy.exe` on Windows) is on the PATH of the shell or launcher that starts servd.
servd resolves that executable when starting its dedicated instance; it does not
install Caddy, use an existing Caddy service, or offer an executable-path setting.
With a version manager, ensure its selected Caddy version resolves from the
project directory as well as from your home directory.

Select the engine in `config.toml`:

```toml
[proxy]
engine = "caddy"
```

This defaults to HTTPS 443 and HTTP 80 redirects. To use unprivileged ports, add:

```toml
[hostnames]
http_port = 18080
https_port = 18443
```

See the [hostname and listener guidance](../proxy-hostnames/#optional-caddy-https).
Both requested ports are strict: missing Caddy, conflicts, or insufficient
permissions fail startup without falling back to native HTTP. Provision low-port
access yourself if needed; servd never elevates Caddy or grants capabilities.
Apply a changed engine with `servd proxy down` followed by `servd proxy up`;
app backends keep running.

Caddy issues certificates from this instance's internal CA, including for fallback
names; it does not request public certificates or automatically install trust.
After the first successful Caddy start, the public root is
`<StateDir>/caddy/data/pki/authorities/local/root.crt` (normally
`~/.local/state/servd/caddy/data/pki/authorities/local/root.crt`).
For client-only trust, use `curl --cacert /path/to/root.crt https://demo.localhost/`
(include the HTTPS port if nonstandard). For browser or OS trust, follow the
explicit user-run [Linux, macOS, Windows, browser, and mobile steps](../proxy-engines/#manual-client-trust-instructions-not-executed-by-servd).
Distribute only `root.crt`, never CA private keys. Every client needs its own trust
setup and working hostname resolution/network access; a QR code supplies neither.

## Verify the build

Every installation method reports version, commit, and build date without reading configuration or starting the dashboard:

```sh
servd version
```

Continue with the [quick start](../quick-start/).
