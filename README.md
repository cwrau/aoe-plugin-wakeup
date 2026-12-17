# aoe-plugin-wakeup

An Agent of Empires plugin that serves scheduled wakeups (messages to sessions) as an MCP server named `wakeup`. It replaces the `aoe-wakeup` skill, script and systemd generator.

Tools (agent-side names `mcp__wakeup__<tool>`): `add`, `list`, `edit`, `cancel`, `fire`, `workdir`.

## Behaviour kept from aoe-wakeup

- One-shot (`when`: anything `date -d` accepts) and recurring (`calendar`: systemd `OnCalendar=`, validated with `systemd-analyze`) wakeups, stored as JSON records under `$XDG_STATE_HOME/aoe-plugin-wakeup/records`. The worker re-arms everything at start, so wakeups survive worker, daemon and machine restarts.
- Anything that came due while the worker was down is delivered once at start with a `delayed since` note; missed recurring runs coalesce into one catch-up. A run less than half the shortest interval after a catch-up is absorbed.
- `conditions` (units, e.g. `work.target`) deliver only while every unit is active. The worker listens for unit state changes on the user D-Bus (no polling), defers a delivery until the unit starts, and resynchronises after a bus reconnect.
- `limits` (`session>80`, `weekly>90@claude`, ...) read the agent-limit usage file. A recurring run below the filter is skipped, a one-shot is held and retried (15 min, then hourly). Missing, stale (30 min) or unreadable data, or an unknown account, delivers anyway with `limit filter unchecked: <why>` in the prefix.
- Delivery: up to 20 attempts, then deferral with capped backoff. One notification once a wakeup is undelivered for 2 h.
- Trashed or deleted target session: the wakeup is cancelled, one notification is sent. The session state is read before every send; if it cannot be read nothing is sent. Archived sessions keep the wakeup (deferred).
- `edit` keeps id and counters, resets deferral when schedule or conditions change.
- Per-session work directory (`workdir`), default `$XDG_STATE_HOME/aoe-wakeup/work/<session>` (the old location, so existing paths stay valid).

## Who may do what

- Identity comes only from the `session_id` the daemon authenticates and passes with every call. A call from the daemon token has no identity and is refused. There is no caller-supplied "me".
- A session reads and changes only its own wakeups (`list` shows nothing else; a foreign id answers "no pending wakeup").
- `session` arguments are targets (exact id or exact title, live sessions only). Anything aimed at another session (`add` with `session`, `edit new_session`, `edit`/`cancel`/`fire` of another session's wakeup via `session`) asks the user first, inside the same tool call (see "Asking the user").
- Limits: a session may have created at most 50 pending wakeups (counted by creator, so wakeups other sessions aimed at it do not use its quota) and the host holds at most 500; at most 8 condition units and 8 limit filters per wakeup (128 bytes each, duplicates dropped); calendar specs up to 128 bytes on one visible line and no more often than every 5 minutes; at most 60 deliveries per session per hour (further ones are deferred and retried, not dropped). Requests for other sessions: messages up to 4096 bytes, at most 200 lines and 10 KiB shown (both messages of an edit together), each fact up to 500 characters; anything that does not fit is refused, never cut. Prompt caps and rates are the host's (see below).
- Messages must be plain visible text: control, zero-width, direction-changing, tag-block, private-use and non-ASCII space characters are rejected (so zero-width-joiner emoji sequences are rejected too). The prompt, the page and the summaries additionally escape anything invisible as `⟦U+XXXX⟧`.
- Every request on an existing wakeup carries a snapshot of it (message, schedule, conditions, owner, creator). Edit, fire and cancel requests and retargets show it in full; the applier refuses when the record differs from the snapshot when the answer arrives. A request without a snapshot is never asked. Add requests for another session check unit conditions only syntactically before asking (no probing of host units); the full check runs when the allowed request is applied.
- A wakeup requested by another session is delivered with `requested by session <id> and approved by the user in the aoe UI` in its prefix; a message changed by another session says so as well. Wakeup ids carry 64 random bits.
- Looking up another session's wakeup id that does not exist is limited to 20 misses per caller per hour (in memory). Imported legacy wakeups keep their old 16-bit-random ids, so only their existence, never their message, can be probed within that limit. Session lookups answer the same text for unknown, ambiguous and archived sessions.
- Condition units: the add-time "unit not found" answer for a session's own wakeups is kept. It does not hide anything a sandboxed agent could not learn anyway, because it can set a condition on any well-formed unit and read `deferred_since` in `list` to see whether the unit is active. Hiding host unit state from sandboxed agents needs an operator allow-list of condition units, which this plugin does not have.
- The probe counter lives in memory and resets when the worker restarts. The host-wide cap of 500 wakeups can be filled by ten sessions that create 50 each; a per-creator share is not implemented.
- Edit, cancel and fire of another session's wakeup compare the request's snapshot against the stored record under the record's lock, so the owner cannot change it between the check and the write.

### Asking the user

Needs an AoE with plugin API 51 and the `mcp.confirm` capability. While it handles the tool call, the worker sends the host `mcp.call.confirm` with the call's own request id; the host shows a "Plugin request" card in the calling session's transcript with a push notification and returns the answer. There is no session parameter, so the plugin can only ask the user of the session that made the call. The card shows a title (`Schedule a wakeup for another session`, `Edit another session's wakeup`, `Move your wakeup to another session`, `Cancel another session's wakeup`, `Deliver another session's wakeup now`), the schedule, the affected sessions as links (live ones only; the rest as text), the conditions, the current state for existing wakeups and the message verbatim. An edit that changes the message shows `New message:` and `Replaces the current message:` with every message line prefixed `│ `, so neither message can fake the other's heading.

The call waits up to 5 minutes. Allowed: the request is applied and the result (`Approved by the user: ...` or `Approved by the user, but it failed: ...`) is the tool result. Denied, unanswered, withdrawn (agent dropped the call, worker restarted) or refused by the host (caps, rates, missing capability): nothing is done and the tool result says why. Caps, rates and the cool-down after a denial are the host's (one open prompt per plugin and session, ten per plugin and session per hour, two minutes after a deny); Allow needs a recent passphrase on a login-gated daemon. No worker method, plugin page or session tool can answer a prompt.

Requests still queued by the previous version (in `approvals.json`) are dropped at the first start: each requester gets one `[aoe-wakeup approval <id>] Dropped by a plugin update ...` message, nothing is applied, and the decision log records `dropped`.

### The Wakeups page

One page: every pending wakeup with a dashboard-only cancel, then the recent decisions (allowed, failed, denied, timed out, cancelled, dropped). Sessions with pending wakeups carry a clock chip with the count (deferred ones are counted; the tooltip says how many wait on conditions), a hidden `wakeups` column and a Wakeups sidebar facet (has wakeups, deferred, recurring, one-shot). The chip is removed when the count reaches zero. All of it updates from engine events, with no polling.

### Security statement

- The decision is the host's: the prompt is answered only through the dashboard or the owner socket, never by the plugin or the agent's MCP credential.
- For sandboxed sessions this is a boundary: they have neither the daemon socket nor a dashboard login, and reach the plugin only through the per-session MCP credential.
- For host sessions this is a guard rail, not a boundary. It stops mistakes and overreach through the tools. A deliberately misbehaving host agent runs as the same user, can reach the daemon's owner socket and answer the prompt, or read and edit the state files directly. Real isolation of host agents from the user account is out of scope.
- Provider calls (`aoe plugin call io.cwrau.wakeup status|import_legacy`) are for the operator; `status` returns counts only.

### Availability

The old design used systemd timers, which fire without aoe running. This plugin keeps its timers in the worker, so wakeups fire only while the aoe daemon and the worker run. Overdue wakeups are caught up and delivered late when the worker starts. `provider.import_legacy` applies the same guards as new wakeups (visible message, session id, unit names, bounded lists); records that fail stay in the legacy directory and are reported.

## Gatekeeper

The gatekeeper plugin's `mcp.rewrite` hook (order 1000, sandboxes) drops a plugin-served entry unless a passthrough rule matches its name, and for sandboxed sessions it sees the entry as a stdio forwarder (`node /aoe/plugin-mcp/forward.mjs ...`) which it would otherwise try to proxy on the host. Verified against gatekeeper's `MakePlan`: with no rule the serve marker is dropped and the forwarder form is proxied (broken); with a passthrough rule both pass. Add to the gatekeeper plugin settings, server rules:

```yaml
- match: wakeup
  mode: passthrough
```

(Same for `jobs` if the jobs plugin is installed.) The entry key is the bare name because the server is offered with `prefix: false`.

## Settings

| Key | Default | Meaning |
| --- | --- | --- |
| `notify_command` | `agent-notification` | Phone push, called `<cmd> -t TITLE MESSAGE` with `AOE_ARTIFACT_DIR` set to the session. Empty disables. |
| `usage_file` | `$XDG_STATE_HOME/agent-limit/usage.json` | Limit-filter data. |
| `legacy_dir` | `$XDG_STATE_HOME/aoe-wakeup` | Old records for `import_legacy`. |
| `work_dir` | `$XDG_STATE_HOME/aoe-wakeup/work` | Per-session work directory base. |

Settings are read at worker start.

## Install

`aoe plugin install <clean copy of this tree>` (the tree must not contain `.aoe-build`), grant the capabilities, restart the daemon once (`aoe serve --restart`), since a serving plugin installed for the first time needs it. Sessions only receive the MCP server when their agent advertises `mcpCapabilities.http`. Requires `go`, `systemd-analyze`, `systemctl`, GNU `date` on the host; `dbus` user bus for unit conditions.

## Development

```sh
go vet ./... && go test -race ./...
```

The end-to-end tests run the real worker over pipes against a simulated host with real timers and the real `systemd-analyze`.

The pages are covered by a Playwright suite (`tests/e2e/run.sh`, runs through `nix-shell`, serves the pages behind a stub bridge host). Timers are CLOCK_REALTIME timerfds (absolute, cancel-on-set), so wakeups follow wall-clock time across suspend and clock changes, like systemd calendar timers.

The page state is one payload (`{version: 3, decisions, wakeups}`) pushed by a shared hub, so the two sections never overwrite each other. The decision log gets 16 KiB (older entries are dropped from the page, not from the log) and the wakeup list 40 KiB; the whole stays under 60 KiB and, if it ever would not, the wakeup list is dropped and the page says so.

Session links: every session shown on the page (the session of a wakeup, requester and target in the decision log) opens that session through the bridge `openSession` call. A link exists only for an id that matches `[A-Za-z0-9][A-Za-z0-9._-]{0,119}` and is listed by `sessions.list` and not trashed (the page checks again on click); anything else, and anything that comes from a title or message, is plain text.

Badges and filter: a session row badge shows when the session's next wakeup fires, in the worker's local time (`14:30` today, `Fri 09:00` within the week, `Nov 5` later this year, `2027-01-05` beyond; `deferred` when every pending wakeup waits on conditions), with the full time and the counts in its tooltip, and opens the page with the link value `session.<id>` (valid session id only). The page has a filter field (`Filter by session, name, project, worktree or branch`) with a `Clear filter` button; the link value fills it, any other link value is ignored. Terms are split on whitespace, ANDed, matched as lowercase plain substrings (no regex, no markup) against id, title, project path, worktree branch and main repo path, and every `workspace_repos` source path, branch and worktree path of every session an entry involves (wakeup owner, requester, target). The filter never hides silently: a status line says "N items hidden by the filter" with a `Show all` button. Filtering is client side and sends nothing.
