---
title: Development
permalink: /development/
---

Run the ordinary Go verification workflow from the repository root:

```sh
go build ./... && go vet ./... && go test ./... -race
```

The repository also provides `just build`, `just lint`, `just test`, `just test-race`, and `just all`. Documentation is a Jigyll consumer: build it with `jigyll build --source docs` and do not add a Node.js, Sass, or second documentation toolchain.

## Real-Caddy functional verification

The ordinary Go suite has no external Caddy prerequisite. To exercise the optional
HTTPS engine against a separately installed real Caddy executable, run:

```sh
go run ./scripts/verify-caddy --caddy /absolute/path/to/caddy
```

Without `--caddy`, the runner looks on PATH; a missing executable fails rather than
skipping. It uses temporary HOME/XDG paths, high local ports, controlled backends,
and client-specific CA trust, not system/browser trust installation or an existing
Caddy service. See the [verification contract and platform limits](../proxy-engines/#verification)
for coverage and safety boundaries. Dashboard interaction needs a separate actual
terminal exercise; a passing client-root TLS probe is not browser-trust evidence.
