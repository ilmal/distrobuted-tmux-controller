# dtc — distributed tmux controller

One dashboard for every tmux session across a Tailscale fleet. Sessions on any
machine show up everywhere: name, host, attached state, activity, a live
preview snippet, a color, a tag.

```
🧭 dtc — tmux fleet  · hub ok · refreshed now ago
34 sessions · 5 attached · sort: color
●  SESSION                HOST          ATT  ACT   TAG         PREVIEW
🔵 k8s                    node1            ·  2h                ...
```

## Architecture

```
 laptop ──agent──┐                     ┌──HTML page── phone/browser
 main   ──agent──┼── heartbeat ──▶ hub (k8s on node1, JSON state)
 node1    ──agent──┘   every 30s       └──/api/v1/*── dtc TUI / ls / attach
                                          │
                                          └─ ssh (or local tmux) for
                                             attach · preview · mutations
```

- **hub** (`dtc hub`) — the single source of *current fleet state*. Tiny Go
  HTTP service + one JSON file. Deployed on k8s with a hostPort, reachable at
  `http://<hub-host>:7331`. Also serves a zero-JS status page at `/`.
- **agent** (`dtc agent`) — runs on every machine (systemd user service).
  Every 30s it reads local tmux and posts a heartbeat. It also keeps a
  `@dtc-title` user option in sync so tmux sets the terminal tab title to
  `<color emoji> <session name>`.
- **dashboard** (`dtc`) — bubbletea TUI. Reads the hub for fleet state,
  performs actions over ssh (or local tmux), then kicks the host's agent for
  an instant re-sync. Falls back to a local-only view if the hub is down.

## Security model (public repo)

Everything machine-specific lives in **gitignored per-machine files** —
`~/.config/dtc/config.toml` + `token`. The repo contains only placeholders
(`config.example.toml`). Auth is a **set of bearer tokens, one per machine**
(hub 0.5.0, SEC-OHD-010): the hub loads a directory of token files, the file
name being the machine it speaks for, and a heartbeat presenting a named
token must claim that same host — anything else is rejected as a forged
origin, so the hub can always tell which machine is calling. The pre-0.5.0
fleet-wide token is still accepted as a wildcard credential during the
rollout, until every enrolled machine carries its own token; **it must be
revoked once the last machine is re-tokened.** Every route requires a valid
token — heartbeats, the API, and the status page (`/`) alike. Agents and the
CLI send `Authorization: Bearer`; a browser can open the status page with
HTTP Basic auth (any username, a token as the password). Tokens are a second
layer, not the only one: the hub listens on the Tailscale interface, and a
NetworkPolicy scopes cluster access to the tailnet/node subnets.
Heartbeat-grown state is capped (distinct hosts, sessions per host,
stale-host pruning) so no caller can grow the hub's state file without limit.

## Install a machine

```bash
git clone https://github.com/ilmal/distrobuted-tmux-controller && cd distrobuted-tmux-controller
go build -o dtc ./cmd/dtc
./install.sh http://<hub-host>:7331 <token>   # binary, config, agent, tmux titles
```

`install.sh` writes the real hub URL and token only to `~/.config/dtc/`,
never prints them, and never touches the repo.

Hub deployment lives in `deploy/` (k8s manifest + Dockerfile). The token is
applied out-of-band: `kubectl -n dtc create secret generic dtc-token --from-file=token=...`.

## Dashboard keys

| | |
|---|---|
| `enter` | attach (local tmux, or ssh + `tmux new-session -A`) |
| `p` | live pane preview (3000 lines, scrollable, session-colored border) |
| `c` / `t` / `r` | set color / tag / rename (applies on the owning host) |
| `n` / `K` | new session on any host / kill (with confirm) |
| `V` | switch view: **colors** (grouped, manual order) ⇄ **flat list** (sortable) |
| `o` | open every session in the group you are on as tabs in this tmux session |
| `⇧↑` / `⇧↓` | move the selected session one place inside its color group |
| `P` | manage colors: reorder the groups, rename them |
| `1`–`5` | sort (flat list only): `1` color · `2` host (grouped, local first) · `3` activity · `4` created · `5` name |
| `s`, `S` | cycle sort, reverse |
| `tab` / `⇧tab` | next / previous host tab (`]` / `[` also work) |
| `0` | the “all” tab |
| `6`–`9` | jump straight to the 1st–4th host tab |
| `/` | filter by name/host/tag (`esc` clears) |
| `R`, `?`, `q` | refresh, help, quit |
| `H` | reveal/hide hosts marked `hidden = true` in config (client machines) |

### Host tabs

The fleet is split into **one tab per machine**, created automatically, plus
an `all` tab — so you tab between computers instead of scrolling one flat
list. The tab bar carries per-host session counts (`all 41 · node1 20 · main 21`)
and is filter-independent, so it always shows where things are. On a
single-host tab the HOST column is dropped and the row gets the width back.

Tabs are ordered local machine first, then alphabetically. A tab whose host
leaves the fleet falls back to `all` rather than showing an empty list.

Client machines (a laptop you sit at, whose sessions are just terminal
windows) can be marked `hidden = true` in `config.toml` — they drop out of
the TUI, `ls`, name resolution, and the hub's web page, with a
`(+N hidden — dtc ls --all)` note so nothing is silently lost. A machine can
also declare *itself* hidden: the agent sends that flag in every heartbeat, so
every dashboard agrees without repeating the setting in each machine's config.
This covers the client machine's **own** view as well — its scratch windows are
the noise the flag exists to remove, and showing them only on the machine you
are least likely to be reading the fleet from is the least useful case. Reveal
with `H` (TUI), `--all` (ls), or `?all=1` (hub page) any time.

Host and color sorts render grouped section headers with per-group counts;
activity freshness is color-coded (green < 5 min, amber < 1 h, dim older).

CLI: `dtc ls [--sort color|host|activity|created|name|cluster]`, `dtc attach NAME`,
`dtc new NAME --host H` (`dtc n H NAME` for short), `dtc mirror NAME`,
`dtc clusters`, `dtc kill NAME`, `dtc color NAME <color|none>`.
`dtc new` attaches to the session it creates; `--detach` leaves it detached.

## Three views

`V` cycles the three ways of reading the same fleet.

- **colors** — one heading per color, and the order is *yours*: `⇧↑`/`⇧↓`
  move a session inside its group, `P` reorders and renames the groups
  themselves. The `1`–`5` sort keys do nothing here; a manual order and a sort
  key would fight, and the manual one wins.
- **flat list** — one sortable list (`1`–`5`, `s`, `S`). A color is only the
  dot on the left, never a sub-heading.
- **clusters** — one heading per cluster (see below). The order is the cluster's
  stored member order, since that order *is* the window layout.

Because nothing is colored by default, the colors view initially renders as a
single plain list — headings only appear once you actually use two or more
colors.

### Opening a whole color

`o` on a color group opens **every session in it as a new window (tab) of the
tmux session dtc is running in** — dtc's own window plus one tab per session,
each attached. A group that spans machines works too: sessions on this host
become local windows directly, and a remote session's window is a shell running
the same `ssh -t <host> tmux new-session -A -s <name>` that `enter` uses.

dtc has to be running inside tmux for this (there is no window to add to
otherwise); it says so instead of failing silently.

## Clusters and mirroring

A **cluster** is a named set of sessions that dtc opened together as tabs in one
terminal window. It exists because the terminal cannot be asked which tabs share
a window: Ghostty on Linux is one process for every window and exposes no window
properties, and a session's sid/pgid do not discriminate either. So dtc records
the sets *it* opened — that is the only authority on the grouping.

Open a group with `o` and the set it just opened is recorded as a cluster named
after the group, automatically. `dtc clusters` lists them; `dtc ls --group
cluster` adds a CLUSTER column; the hub page renders them above the hosts.

`m` in the clusters view (or `dtc mirror NAME`) opens that cluster's members as
tabs **here**, in the cluster's stored order — reproducing the layout is the
point, so the order is reproduced with it. A member whose host is offline is
reported and skipped; the rest still open. Clusters are stored on the hub, like
the palette, so they survive a machine being down and are the same from every
dashboard.

## Colors and Ghostty tabs

Colors, tags and titles are stored as tmux user options (`@dtc-color`,
`@dtc-tag`, `@dtc-title`) **on the owning host** and mirrored to the hub, so
they're consistent no matter which dashboard you use.

There are nine colors, in a deliberately **pastel** palette so a full column of
dots stays calm on a dark terminal:

| | name | emoji |
|---|---|---|
| `217` | red | 🔴 |
| `216` | orange | 🟠 |
| `222` | yellow | 🟡 |
| `157` | green | 🟢 |
| `159` | cyan | 🔷 |
| `153` | blue | 🔵 |
| `183` | purple | 🟣 |
| `218` | pink | 🌸 |
| `250` | gray | ⚪ |

**Nothing is colored until you say so.** A new session starts plain, and the
fleet starts as one list; `c` gives a session a color, `o` opens a whole group,
and `dtc color NAME none` clears one again. A color you set means exactly what
you decided it means.

Renaming a color (`P`, then `r`) changes only its **label** — the key stored on
the session never moves, so a rename can never orphan a session. The palette's
order and labels, and each group's manual session order, live **on the hub**,
not in per-machine config or a tmux option: a color group spans machines, so
one write is what keeps every dashboard grouping the fleet identically.

### Reading a row

```
●  SESSION     HOST   ATT  ACT   TAG    PREVIEW
🔵 k8s         node1     ·   2h    infra  kubectl get pods
```

- **`ATT`** — whether a client is currently attached.
- **`ACT`** — time since the last activity, colored by freshness (green
  < 5 min, amber < 1 h, gray < 24 h, dim older). This is the row's *only*
  freshness signal; the leading dot is the session's color, not its age.

Ghostty (as of 1.3.x) has **no tab-color escape sequence** — the OSC 6 PR was
rejected upstream ([#12858](https://github.com/ghostty-org/ghostty/pull/12858)),
tab color via keybind/AppleScript is still open
([#11498](https://github.com/ghostty-org/ghostty/issues/11498)). So dtc puts
the color in the tab *title* as an emoji dot (🔴🟠🟡🟢🔷🔵🟣🌸⚪) via
`set-titles` — the tab reads e.g. `🔴 proj`. When Ghostty grows a real
tab-color OSC, the agent is the single place to add it.

## API

```
GET  /healthz            liveness (no auth)
GET  /                   HTML status page (bearer token; a browser prompts for
                         HTTP Basic — any username, the token as the password)
POST /api/v1/heartbeat   agent: {host, tmux_version, os, arch, hidden, sessions[]}
GET  /api/v1/sessions    fleet state + palette + group order + clusters
PATCH /api/v1/meta       dashboard: optimistic color/tag patch (pinned 90s)
GET  /api/v1/palette     the fleet's colors in display order, with labels
PUT  /api/v1/palette     replace palette order/labels (must name all nine once)
PUT  /api/v1/order       replace one color group's manual session order
GET  /api/v1/clusters    the fleet's named tab groups
PUT  /api/v1/clusters    create or replace one cluster {name, members[]}
DELETE /api/v1/clusters/{name}  delete one cluster
```

`/api/v1/sessions` carries the palette, the order and the clusters alongside the
hosts, so a dashboard renders the fleet exactly as every other one does from a
single fetch. The two `PUT`s reject payloads that would leave the fleet
inconsistent: a palette that does not name each of the nine colors exactly once
is refused, and an order that names a session that is gone, or one that is no
longer in that group, is dropped rather than stored.

Clusters diverge from orders on purpose. A cluster is the set of sessions dtc
opened together as tabs in one terminal window — the terminal exposes no window
API, so dtc's own record is the only authority on the grouping. Membership is
not implied by anything on the session, so a cluster's members are **not**
validated against live sessions: one on an offline machine is kept, and only the
heartbeat prunes a member whose host has gone. A recolor therefore leaves
clusters untouched, where it does rewrite the color groups' orders.
