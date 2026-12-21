---
title: Commands and static serving
permalink: /commands/
---

A registered project starts from exactly one command. The public terms are **explicit command**, **repository command**, **resolved command**, and **runtime command**. servd does not use a launcher model.

## Choose a command

An **explicit command** is stored with a registration. At each start, servd checks that the registered directory exists and uses its explicit command if set. Otherwise, it reads the **repository command** from the registered root.

For a shared `project.toml`, put `cmd` under `[servd]`. Other tables are ignored. A `project.toml` without `[servd]` provides no repository command.

```toml
# project.toml
[servd]
cmd = "bundle exec middleman serve --bind {host} --port {port}"
```

A standalone `.servd.toml` uses the same command at the top level.

```toml
# .servd.toml
cmd = "bundle exec middleman serve --bind {host} --port {port}"
```

Choose one source. If both `.servd.toml` and `project.toml` with `[servd]` exist, repository command discovery fails. In either format, `cmd` must be a nonblank string. Unreadable or malformed files are errors. Unknown fields are ignored. servd never searches parents or infers commands from Procfiles, framework files, package scripts, recipes, directory contents, installed tools, `PATH`, or global rules. Run `servd which` in a registered project to see the source and resolved command.

The resolved command substitutes literal `{host}` and `{port}` and exports `HOST` and `PORT`. macOS and Linux execute through `sh`; Windows executes through `cmd.exe`. The runtime command is the concrete command retained for the latest supervised attempt, not desired configuration.

## Register deliberately

```text
servd add <path>
servd add <path> -- <command>...
```

`<path>` must exist and be a directory. Path-only registration requires a valid repository command. The second form needs exactly one path before `--` and at least one argument after it; trailing values are an argument vector, so platform-specific shell quoting preserves them as arguments. `&&` after `--` is not shell syntax. Invoke a shell explicitly when needed:

```sh
servd add . -- sh -c 'first && second'
```

servd assigns the slug and an available backend port. Allocation excludes both configured next-start and live public listeners: native HTTP, or Caddy HTTP and HTTPS. Explicit registration on a reserved listener port fails. Before starting a stopped site, servd rechecks its saved port. If occupied or reserved, it saves the next free port at or above `port_range_start`, skipping registered ports and reserved listeners, then resolves `{port}` and exports `PORT` with the replacement. A running site is left untouched; an available saved port is reused on restart. The primary hostname does not change. The dashboard registration form is path-only and keeps its form open with the repository-command error when invalid.

To register and start a project in one step, run `servd up --ensure` in a configured directory or specify one directory, as in `servd up --ensure ./docs`. A new registration requires a valid repository command and gets the same slug and port allocation as `servd add`. Repeating the command reuses the registration and leaves a running process in place. With `--ensure`, an argument always names a directory, even if a slug matches. You cannot combine it with `--all`.

`add` never updates a registration. Replace an explicit command by removing and re-adding the site. To use the repository command again, omit the trailing command arguments.

```sh
servd rm acme
servd add ~/clients/acme -- npm run dev

servd rm acme
servd add ~/clients/acme
```

Edits to a repository command take effect on the next start. Run `servd restart acme` to apply them immediately. An invalid command leaves a running process in place. The site reports an error and you can still stop it.

## Select a target

`up`, `down`, `restart`, `status` (`ls`), `logs`, `open`, `link`, `copy`, `which`, and `rm` accept a site slug or a registered root directory path. Lookup checks the exact slug first, then the absolute, cleaned path relative to your working directory. An exact registered path wins over filesystem-identity matches (such as symlinks); ambiguous identity matches require a slug.

```sh
servd status ./docs/
servd restart api ./docs/
servd copy /absolute/project/path
```

For example, `servd which docs` selects the slug `docs`, while `servd which ./docs/` selects the registered directory. Explicit paths to registered sites need no repository configuration. Only `up --ensure` can register a directory during startup. An exact registered path remains selectable even if the directory no longer exists, allowing stale registrations to be removed.

Without a target, commands select the current directory if it contains `.servd.toml` or a `[servd]` table in `project.toml`. If the directory is unregistered, `up --ensure` registers it, `status --json --single` reports `unregistered`, and other site commands require registration first.

Outside a configured directory, ordinary `status` lists all sites. `--single` requires a target there. Other site commands require explicit targets or their existing `--all` option.

`up`, `down`, and `restart` accept mixed slug/path lists. All targets must resolve before any site is started, stopped, or restarted. `--all` selects all registered sites, bypasses cwd inference, and cannot be combined with positional targets. Other site commands accept at most one target.

`servd link` prints only the selected site's primary URL followed by a newline to stdout. It uses the live proxy's effective endpoint and does not open a browser or touch the clipboard:

```sh
servd link acme
servd link ./docs/
url=$(servd link)
```

`servd copy` writes the same primary URL to the system clipboard through the terminal's OSC 52 protocol, emits no separate success text, and does not open a browser. `servd open` prints that URL and requests it in the default browser.

Public URLs in `add`, ordinary start/restart and status output, `link`, `open`, and `copy` use native HTTP or Caddy HTTPS and its primary serving port. They omit HTTP 80 and HTTPS 443 and retain custom ports and the trailing `/`. Live engine, port, bind, and hostname settings take precedence over desired edits until `servd proxy down` then `servd proxy up`. With the proxy stopped, these URLs describe the next start.

For a running site, `up` and `status` with `--json --single` return the public URL when the proxy is running and accepting connections. Otherwise, `url` points directly to the backend over HTTP. `servd proxy status` includes the engine's landing URL at `servd.<effective primary suffix>`. Structured status exposes it as `proxy.landing_url`. See [Automation and JSON](../automation/) for the public schema.

After target selection, command-resolution and operation errors are isolated per site. Bulk operations attempt all selected sites, report every failure, and exit nonzero if any fail. Ordinary `status` can show all rows despite an error, while a targeted invalid site exits nonzero. `status --json --single` reports a registered site's error in the object and exits successfully. `down` still stops a running site whose next command is invalid.

`servd rm ./docs/` stops and unregisters the selected site; it does not delete the directory or its files. Selection for stopping, log access, and removal does not depend on a valid repository command.

## Serve static files

`servd static` is a foreground HTTP server. It does not register, supervise, detach, or load `config.toml`.

```text
servd static [--host <host>] [--port <port>] [--dir <directory>]
```

It accepts no positional arguments. `--dir` defaults to the current directory. Listener values come from flags, then `HOST`/`PORT`, then `127.0.0.1` and `8080`; host must be nonempty, port must be 1–65535, and root must be readable directory. Invalid input fails before listening.

Static serving is never auto-selected. Use `cmd = "servd static"` as the repository command or register `servd add ./public -- servd static`. The server serves files and directory-local `index.html` below the resolved root. Missing paths and directories without an index are 404. It has no directory listings or SPA fallback. Any dot-prefixed path segment is 403, including `.well-known`. Symlinks must resolve inside the root and may not expose a hidden segment.

## Migration

Existing nonblank registration commands remain explicit. Otherwise configure a repository command or remove and re-add with an explicit command. Convert a Procfile entry such as `web: bundle exec middleman serve -p $PORT` to `cmd = "bundle exec middleman serve -p $PORT"`. Replace former static detection with `cmd = "servd static"`. `launchers.toml` and former custom rules are ignored. Replace any persisted `servd __static` command with `servd static`.
