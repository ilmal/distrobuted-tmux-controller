<p align="center">
  <img src="site/logo.svg" width="88" height="88" alt="dtc logo">
</p>

<h1 align="center">dtc — distributed tmux controller</h1>

<p align="center">
  <b>One dashboard for every tmux session on your fleet.</b><br>
  Sessions on any machine show up everywhere — name, host, attached state,<br>
  activity, a live preview, a color, a tag — and you attach with one keystroke.
</p>

<p align="center">
  <a href="https://dtc.ilmal.se"><b>Read the write-up →</b></a>
  &nbsp;·&nbsp;
  <a href="#quick-start">Quick start</a>
  &nbsp;·&nbsp;
  <a href="#architecture">Architecture</a>
  &nbsp;·&nbsp;
  <a href="#the-dashboard">The dashboard</a>
  &nbsp;·&nbsp;
  <a href="#api">API</a>
</p>

<p align="center">
  <img alt="Go" src="https://img.shields.io/badge/go-1.27-00add8?logo=go&logoColor=white">
  <img alt="tmux" src="https://img.shields.io/badge/tmux-3.2%2B-1bb91f?logo=tmux&logoColor=white">
  <img alt="Tailscale" src="https://img.shields.io/badge/tailscale-fleet-242424?logo=tailscale&logoColor=white">
  <img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue">
</p>

```
🧭 dtc — tmux fleet  · hub ok · refreshed now ago
34 sessions · 5 attached · sort: color
●  SESSION                HOST          ATT  ACT   TAG         PREVIEW
🔵 api                    node1           ·  2h    infra       go test ./...
🟢 logs                   node1         ✓  11h                tail -f app.log
🔴 shell                  laptop          ·  5m                ~/src/proj
```

You run many terminals across many machines. dtc gives you one place to see
them all, colour and tag them into groups, preview any one, and open a whole
group as tabs in a single window — from anywhere on the fleet.

## Quick start

```bash
git clone https://github.com/ilmal/distrobuted-tmux-controller
cd distrobuted-tmux-controller
go build -o dtc ./cmd/dtc
./install.sh http://<hub-host>:7331 <token>   # binary, config, agent, tmux titles
```

`install.sh` writes the real hub URL and token only to `~/.config/dtc/` (mode
600), never prints them, and never touches the repo. Run it **on each machine**
you want in the fleet. Then just run `dtc`.

Run the hub once, anywhere reachable by the fleet (a box with a hostPort, or
the k8s manifest in `deploy/`):

```bash
dtc hub --addr 0.0.0.0:7331 --data /var/lib/dtc/state.json --tokens-dir /etc/dtc
```

`dtc <TAB>` completes fleet session names (`dtc api`, `dtc logs<tab>` …).

## Architecture

```
 node1  ──agent──┐                     ┌── HTTP page ── phone / browser
 node2  ──agent──┼── heartbeat ──▶ hub ┤
 laptop ──agent──┘   every 30s         └── /api/v1/* ── dtc TUI · ls · attach
                                          │
                                          └─ ssh (or local tmux) for
                                             attach · preview · mutations
```

Three roles in one binary:

- **hub** (`dtc hub`) — the single source of *current fleet state*. A small Go
  HTTP service and one JSON file. Serves a zero-JS status page at `/`.
- **agent** (`dtc agent`) — runs on every machine (systemd user unit). Every
  30 s it reads local tmux and posts a heartbeat. It also keeps a
  `@dtc-title` tmux user option in sync, so the terminal tab reads
  `<color emoji> <session>`.
- **dashboard** (`dtc`) — a [bubbletea](https://github.com/charmbracelet/bubbletea)
  TUI. Reads the hub for fleet state, performs actions over ssh (or local
  tmux), then kicks the host's agent for an instant re-sync. Falls back to a
  local-only view if the hub is unreachable.

Nothing but the hub's URL, a token and per-host ssh aliases is machine-local —
and all of that lives in a **gitignored** `~/.config/dtc/config.toml`, never in
the repo.

## Security model

Auth is a **set of bearer tokens, one per machine**: the hub loads a directory
of token files, the file name being the machine it speaks for, and a heartbeat
presenting a named token must claim that same host — anything else is rejected
as a forged origin, so the hub always knows which machine is calling. Every
route requires a valid token (heartbeats, the API and the status page alike).
Agents and the CLI send `Authorization: Bearer`; a browser opens the status page
with HTTP Basic (any username, a token as the password).

Tokens are a second layer, not the only one: the hub binds the tailnet/private
interface, and the bundled NetworkPolicy scopes cluster access to your subnet
ranges. Heartbeat-grown state is capped (distinct hosts, sessions per host,
stale-host pruning) so no caller can grow the state file without limit.

## The dashboard

`dtc` opens the fleet on the flat list sorted by most recent activity first —
the newest thing you touched is the first row. A tab per machine (plus `all`),
colour groups with a manual order you control (`V`), a live pane preview, and
one-key attach. In the flat list the cursor stays on its row across refreshes,
so an opened session floating to the top shifts the rest up under you instead
of yanking your selection.

| | |
|---|---|
| `enter` | attach (local tmux, or ssh + `tmux new-session -A`) |
| `ctrl+enter` | open the selected session in a new **Ghostty tab or window** (tab on Ghostty ≥1.2 via `+new-tab`, window on 1.1–1.3 via `+new-window`); outside Ghostty it falls back to a new tmux window. Focus and your row stay in dtc — repeated presses walk down the list, one session per press. Ghostty must not eat the key: put `keybind = ctrl+enter=unbind` in `~/.config/ghostty/config` (Ghostty binds Ctrl+Enter to fullscreen by default). Finding the hosting surface reads the environment of dtc's own process — or, inside tmux, of the tmux client (`/proc`, Linux) — so on other OSes inside tmux it degrades to the tmux window. |
| `→` / `←` | live pane preview (3000 lines, scrollable) / back |
| `c` / `t` / `r` | set color / tag / rename (applies on the owning host) |
| `n` / `K` | new session on any host / kill (with confirm) |
| `V` | cycle views: **colors** ⇄ **flat list** ⇄ **clusters** |
| `o` | open every session in the group you are on as tabs, here |
| `⇧↑` / `⇧↓` | move the selected session within its color group |
| `P` | manage colors: reorder the groups, rename them |
| `1`–`5`, `s`, `S` | sort (flat list): color · host · activity · created · name |
| `tab` / `⇧tab` | next / previous host tab (`]` / `[`) |
| `0` | the `all` tab |
| `/` | filter by name/host/tag (`esc` clears) |
| `R`, `?`, `q` | refresh, help, quit |
| `H` | reveal hosts marked `hidden` (client machines) |

**Host tabs.** The fleet is split into one tab per machine, created
automatically, plus an `all` tab — tab between computers instead of scrolling
one list. The tab bar carries per-host counts and is filter-independent.

**Client machines** (a laptop whose sessions are just scratch terminals) can be
marked `hidden = true` in config — they drop out of the TUI, `ls`, name
resolution and the hub page, with a `(+N hidden)` note so nothing is lost. A
machine can also declare *itself* hidden in its heartbeat, so every dashboard
agrees without repeating the setting. Reveal with `H` / `ls --all` / `?all=1`.

**Colors are labels you choose, not statuses.** Nothing is coloured until you
say so. Nine pastel colours keep a full column of dots calm on a dark terminal:

| red 🔴 | orange 🟠 | yellow 🟡 | green 🟢 | cyan 🔷 | blue 🔵 | purple 🟣 | pink 🌸 | gray ⚪ |
|---|---|---|---|---|---|---|---|---|

Renaming a colour changes only its label — the key stored on the session never
moves, so a rename can't orphan a session. The palette (order + labels) and
each group's manual order live **on the hub**, so a group spanning machines
looks identical from every dashboard.

**Opening a whole colour.** `o` opens every session in the cursor's group as a
new window (tab) of the tmux session dtc runs in — dtc's own window plus one
tab per session, each attached; across machines too (`ssh -t … tmux
new-session -A`). The set is recorded as a **cluster**, so you can reopen the
same layout later with `m` / `dtc mirror NAME`.

**Terminal tab titles.** Ghostty (and most terminals) have no tab-colour
escape sequence, so dtc puts the colour in the tab *title* as an emoji via
`set-titles` — the tab reads e.g. `🔴 proj`.

CLI: `dtc ls [--sort color|host|activity|created|name|cluster]`,
`dtc attach NAME [--host H]` (`--print` shows the command instead of running
it, `--host H` skips the hub lookup), `dtc new NAME --host H` (`dtc n H NAME`),
`dtc mirror NAME`, `dtc clusters`, `dtc kill NAME`, `dtc color NAME <color|none>`.

## API

```
GET    /healthz                 liveness (no auth)
GET    /                        HTML status page (bearer, or Basic auth)
POST   /api/v1/heartbeat        agent: {host, tmux_version, os, arch, hidden, sessions[]}
GET    /api/v1/sessions         fleet state + palette + group order + clusters
PATCH  /api/v1/meta             dashboard: optimistic color/tag patch (pinned 90s)
GET    /api/v1/palette          the fleet's colors in display order, with labels
PUT    /api/v1/palette          replace palette order/labels (must name all nine once)
PUT    /api/v1/order            replace one color group's manual session order
GET    /api/v1/clusters         the fleet's named tab groups
PUT    /api/v1/clusters         create or replace one cluster {name, members[]}
DELETE /api/v1/clusters/{name}  delete one cluster
```

`/api/v1/sessions` carries palette, order and clusters alongside the hosts, so
a dashboard renders the fleet exactly as every other one does from a single
fetch. Writes that would leave the fleet inconsistent are refused: a palette
must name each of the nine colours exactly once, and an order naming a gone or
misplaced session is dropped rather than stored.

## Development

```bash
make check      # go vet + go test -race — the pre-deploy gate
make test       # the full unit + end-to-end suite
```

Tests use a fake `tmux` on `PATH` and a real in-process hub, so they never
touch your live sessions. `install.sh` also drops a bash-completion file so
`dtc <TAB>` completes fleet session names.

## License

MIT.
