---
title: CLI reference
permalink: /cli-reference/
---

## Commands

| Command | Purpose |
| --- | --- |
| `servd add <path> [--slug] [--port] [--host-prefix] [-- <command>…]` | Register one project. `--no-worktree-prefix` disables detected linked-worktree prefixing. |
| `servd rm [slug\|path]` | Stop and unregister a site; project files remain. |
| `servd which [slug\|path]` | Show the selected source and resolved command. |
| `servd static [--host] [--port] [--dir]` | Run the foreground static server. |
| `servd status [slug\|path]` / `servd ls [slug\|path]` | Show one selected site or all sites. `--json` emits an inventory. `--json --single` emits one site object. |
| `servd up [slug\|path…]` | Start selected sites. `--all` selects every site. `--ensure` registers one directory if needed. `--wait` waits for readiness with a per-site `--timeout`. `--json` emits an array, or one object with `--single`. |
| `servd down [slug\|path…]` | Stop selected sites; `--all` selects every site. |
| `servd restart [slug\|path…]` | Restart selected sites; `--all` selects every site. |
| `servd logs [slug\|path] [-f]` | Read or follow site output. |
| `servd open [slug\|path]` | Open a site's primary URL by slug or registered root directory. |
| `servd link [slug\|path]` | Print a site's primary URL to stdout. |
| `servd copy [slug\|path]` | Copy a site's primary URL through the terminal clipboard protocol. |
| `servd proxy` | Run the proxy in the foreground; `--enable-mdns` selects `.local` for this run. |
| `servd proxy up`, `down`, `status` | Manage or inspect the background proxy. |
| `servd hosts sync`, `status`, `clean` | Manage only servd's hosts-file block. |
| `servd doctor` | Check settings, ports, and hostname resolution. |
| `servd version` / `servd --version` | Print version, commit, and build date. |
| `servd` / `servd tui` | Open the interactive dashboard. |

Target selection and primary URLs are described in [Commands and static serving](../commands/). `open`, `link`, `copy`, dashboard links, and ordinary status URLs always use a site's primary hostname; configured fallback aliases remain routable but are not automatically chosen.

Public URLs use the live native HTTP or Caddy HTTPS endpoint, not unapplied desired settings. When stopped they describe the desired next start without claiming availability. Default protocol ports are omitted; custom ports and trailing `/` are retained. Site backend `port` and HTTP `direct_url` are unchanged. `status --json` adds always-present proxy `engine`, `scheme`, `http_port`, `https_port` (`0` native), and `landing_url`; proxy `port` is the primary serving port (Caddy HTTPS, not its HTTP redirect port). See [Automation and JSON](../automation/) for the complete schema and availability semantics.
