---
title: Development
permalink: /development/
---

Run the ordinary Go verification workflow from the repository root:

```sh
go build ./... && go vet ./... && go test ./... -race
```

The repository also provides `just build`, `just lint`, `just test`, `just test-race`, and `just all`.

## Documentation website

Documentation uses Jigyll 1.15.0 or later with the vendored [Docside](https://github.com/reidransom/docside) theme at commit `ff0b681889a894cdababfed16df45e6c3c11d4c5`. The installer records the source and archive checksum in `docs/_theme/docside.source.json`.

Build with `jigyll build --source docs` or preview with `jigyll serve --source docs`. The theme ships compiled assets; do not add a Node.js, Sass, or second documentation toolchain.

The local theme catalog offers Dark (the Ice palette), Light, and Auto. Local theme customizations also allow a palette-backed Dark mode in `assets/color-mode.js`; preserve these when updating the vendored theme.

To update the theme, run `jigyll new .scratch/docside-update --theme reidransom/docside@<tag-or-full-commit-SHA>` from the repository root. Replace `docs/_theme/docside/` and `docs/_theme/docside.source.json` with the generated copies under `.scratch/docside-update/_theme/`, update the commit above, and rebuild.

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
