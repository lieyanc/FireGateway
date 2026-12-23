# FireGateway HTTP API

## Cluster, node and aliases

These management endpoints require an administrator. Node-to-node traffic does not use the management API at all: it runs over a private mutual-TLS link on `cluster.peerPort`. The shared state covers rules, aliases, user accounts, tenants and API token hashes, so both nodes serve the same configuration and authenticate the same users. It never contains the peer token or the router credentials.

Both nodes accept every write. A write applies on the node that received it at once and reaches the peer with the next merge, usually within a second; while the peer is offline it merges when the peer is back. Edits of different items on the two nodes all survive; for the same item, the later edit wins. See [the deployment guide](ha-openwrt.md) for details.

- `GET /api/cluster`: `{enabled, nodeId, peerId?, clusterId?, mode, primary?, role, serving, ready, sync, peer, ingress, issues, details}`. Standalone nodes return the same shape with `enabled: false`.
  - `mode` is `failover`, `active` or `standalone`. `primary` is the configured node that takes ingress first in failover mode.
  - `role` is `primary` (owns the router's ingress) or `backup` in failover mode, `active` in active mode, `standalone` otherwise.
  - `serving` is true while this node forwards new connections: in failover mode while the router's DNAT points here, in active and standalone mode always. `ready` means every active rule that runs on this node is bound.
  - `sync` is `synced` (both nodes hold the same shared state), `syncing` (a merge is under way), `offline` (the peer is unreachable; local writes merge later), `error` (reachable but misconfigured) or `standalone`.
  - `peer` is `{state, role?, ready, serving}`. `state` is `online`, `offline`, `error` (which never triggers takeover) or `unknown`.
  - `ingress` is `{state, owner?, address?}`. `state` is `observed`, `switching` (this node is pointing the router at itself), `unavailable` (the router API failed), `unknown`, or `none` in active and standalone mode.
  - `issues` is a list of `{code, message?}` with stable codes: `peer_offline`, `peer_error`, `sync_error`, `not_ready`, `peer_not_ready`, `router_unavailable`, `ingress_error`, `ingress_unknown`, `ingress_elsewhere`, `rule_problem` (a rule that cannot run on some node, such as two rules merged from both nodes that share a port), `legacy_overrides` (per-rule overrides of earlier releases that no longer apply; the message lists the rule IDs).
  - `details` holds `{revision, checksum, peerChecksum?, digest?, peerDigest?, epoch, peerEpoch, lastSync?}`. `checksum` covers the content of the shared state, so equal checksums mean equal configuration; `revision` only counts changes on this node. `epoch` counts changes of the traffic owner.
- `GET /api/cluster/config`: saved node-local connection settings `{nodeId, cluster, peerTokenConfigured, routerPasswordConfigured, restartRequired, identityLocked}`. `cluster` is null in standalone mode; otherwise it contains the fields in the deployment guide. `peerToken` and router `password` are always returned as empty strings. Responses are not cacheable.
- `PUT /api/cluster/config` with `{nodeId, cluster}`: validate and atomically save connection settings for the next process restart. `cluster.mode` is `failover` (default) or `active`; failover mode also requires `primary` and the router fields. Blank or omitted secret fields retain the latest saved secrets. This endpoint validates local CA files without contacting either device. Returns the same redacted shape as GET. An enabled cluster cannot be disabled or assigned a different node ID, peer ID or cluster ID through this endpoint. A pending first activation can be cancelled with `cluster: null` before restarting.
- `POST /api/cluster/test-peer`: use the saved connection (including pending settings) to send one authenticated heartbeat; returns `{connected: true, nodeId}` or 502 on connection, authentication or identity failure. Does not save, merge, apply pending settings or contact OpenWrt. The peer must already be running matching settings.
- `POST /api/cluster/switchover` with `{target}`: failover mode only. Make `target` (this node or its peer) the primary, which then points the router at itself. Either node can request it. Switching to the peer requires it online and ready; switching to this node while the peer is offline is a manual takeover. Returns the new status, or 409 with the reason.
- `GET /api/cluster/snapshot`: download the shared state, without credentials.
- `GET /api/node`: `{id, addresses, rules, legacyOverrides, rulesFile}`. `rules` lists how each rule resolves on this node: `{id, localHost, targetHost, node?, error?}`, where `node` names the other cluster member a rule runs on instead. `legacyOverrides` lists rule IDs that still have overrides of earlier releases.
- `DELETE /api/node/overrides`: drop those overrides once they are expressed with aliases; returns the same shape as GET.
- `GET /ready`: public, 200 only while this node forwards and every active rule that runs here is listening; otherwise 503. Does not probe target application health.

### Aliases

Aliases name addresses, like a hosts file shared by both nodes. A rule's `localHost` and `targetHost` take an IP address, a DNS host name, an alias, `self` or a node ID. Names are looked up in this order:

1. `self`: this node's LAN address (`cluster.address`), or `127.0.0.1` on a standalone node.
2. A node ID: that node's LAN address.
3. An alias: its address for this node, else its default address. The value may itself be an alias.
4. Anything else is used as is, and host names go to the system resolver.

A rule whose listen address resolves to the other node's address runs only on that node; on this one its state is `remote`. Rule writes are refused if they would make rules overlap, or fail to resolve, on any node.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/aliases` | – | `{nodes: {id, address?, self}[], builtin: Alias[], items: Alias[]}`. Members may read it, but see names only |
| `PUT /api/aliases/{name}` | `{address?, nodes?, remark?}` | `Alias`; creates or replaces. Administrators only |
| `DELETE /api/aliases/{name}` | – | `204`; `409 conflict` while a rule or alias uses it |

```ts
type Alias = {
  name: string               // lowercase host name; not an IP, "self", "localhost" or a node ID
  address?: string           // default for every node
  nodes?: Record<string, string>   // per node ID; at least one of address or nodes
  remark?: string
  resolved: Record<string, string> // what the name stands for on each node
  errors?: Record<string, string>  // nodes where it cannot be resolved
  usedBy?: string            // a rule or alias that refers to it
}
```

### Rule versions

Rule writes accept `If-Match` with the ETag from `GET /api/rules`; successful rule writes return the new ETag. The ETag is a version of the rules the caller can see, plus the caller's tenant record, so changes to another tenant's rules do not invalidate it and it reveals nothing about them. A write whose `If-Match` no longer matches, for example because the rules changed meanwhile on the peer, returns `409 conflict`. The web UI sends it automatically.

The node link is not part of this HTTP API. Each node serves it on `cluster.address:cluster.peerPort` (default 9091) with mutual TLS 1.3: both nodes derive the same private CA from `peerToken` and the cluster ID, and each presents a certificate naming its node ID. Requests use protocol 5 (`heartbeat`, `sync`, `claim`), so both nodes must run releases with the same protocol. Requests must also match the cluster identity, sender and receiver node IDs, and the settings both nodes must share (mode, primary, addresses, router, redirects). User cookies and API tokens are never accepted there.

Legacy `forward` imports and exports remain supported. `rulesFile` holds the shared state of a node; in a cluster it is a view of the adjacent `<rulesFile>.sync.json` ledger, which records the version of every item. On first cluster activation, existing standalone rules are adopted. Rules files of earlier releases are upgraded on start. See [deployment and recovery](ha-openwrt.md).

The web UI and the HTTP API share one listener (`api.host:api.port`, default `127.0.0.1:8080`). The UI is served from `/`; the API lives under `/api`.

Conventions:

- JSON in and out, `camelCase` keys. Timestamps are RFC 3339 strings unless noted (`t` fields in metric points are unix seconds).
- Byte counters are integers in bytes; rates are bytes per second.
- Errors: non-2xx status with `{"error": "<code>", "message": "<human readable>", "field"?: "<field path>"}`. Codes used: `bad_request`, `validation`, `unauthorized`, `forbidden`, `not_found`, `conflict`, `quota_exceeded`, `rate_limited`, `not_initialized`, `already_initialized`, `unavailable`, `internal`, `not_supported`.

## Authentication

Accounts belong to one of two roles:

- **Administrators** (`admin`) see and manage everything: all rules, users, tenants, cluster, node, settings, DNS and updates.
- **Members** (`member`) belong to exactly one tenant. All members of a tenant have the same rights. A member sees and manages only the tenant's rules, together with their connections, metrics, events and log records. Every other endpoint returns `403 forbidden`.

Two ways to authenticate:

1. **Session cookie** `fg_session` (HttpOnly, SameSite=Lax), set by `login`/`setup`. For cookie-authenticated `POST/PUT/PATCH/DELETE` requests, a present `Origin` header must match the request host (CSRF defense). Browsers send it automatically; the UI must use same-origin `fetch` with `credentials: "same-origin"`.
2. **API token** `Authorization: Bearer fgw_...` created in the UI. A token acts as the user who created it, with that user's current role and tenant. Disabling or deleting the user disables the token as well.

When no administrator exists yet (`initialized=false`), the server log prints a one-time **setup token** on startup, and `POST /api/auth/setup` requires it.

**Account recovery.** Run `firegateway -reset-auth` on a stopped node. It changes nothing else, and its next start prints a recovery setup token. Setup with that token does one of two things:

- If an account with that username exists, it resets the password and makes the account an enabled administrator.
- Otherwise it creates a new administrator.

Either way, every session of that account is signed out. Recovery ends after one successful setup. In a cluster, the reset is an ordinary write of the shared accounts, so it reaches both nodes.

Public endpoints (no auth): `GET /health`, `GET /ready`, `GET /api/version`, `GET /api/auth/state`, `POST /api/auth/login`, `POST /api/auth/setup`. Everything else under `/api` returns `401 unauthorized` without valid credentials.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/auth/state` | – | `AuthState` |
| `POST /api/auth/setup` | `{setupToken, username, password}` | `200 {id, username}` + cookie. `409 already_initialized`, `403 forbidden` (bad token) |
| `POST /api/auth/login` | `{username, password}` | `200 {id, username}` + cookie. `401` (also for disabled users), `429 rate_limited` (after repeated failures; `Retry-After` header) |
| `POST /api/auth/logout` | – | `204` |
| `POST /api/auth/password` | `{currentPassword, newPassword, username?}` | `200 {id, username}`. Signs out the caller's other sessions; re-issues the caller's cookie |
| `GET /api/auth/tokens` | – | `{items: ApiToken[]}`: the caller's own tokens |
| `POST /api/auth/tokens` | `{name}` | `201 {token: string, item: ApiToken}` — `token` is shown only once |
| `DELETE /api/auth/tokens/{id}` | – | `204`; `404` for another user's token |

Password rules: 8–128 characters. Username: 1–64 characters, unique regardless of case.

```ts
type AuthState = {
  initialized: boolean       // an enabled administrator exists
  setupAvailable: boolean    // the setup form applies: first start, or recovery after -reset-auth
  authenticated: boolean
  userId?: string; username?: string
  role?: "admin" | "member"
  tenantId?: string; tenantName?: string   // members only
}
type ApiToken = { id: string; name: string; prefix: string; createdAt: string }
```

Upgrading from a single-admin release keeps working credentials: every node turns its old administrator, its API tokens and its open sessions into an administrator account at startup. In a cluster the accounts of both nodes then merge. If both nodes had an account with the same username, the younger one gets the suffix `-` plus the last four characters of its ID; rename or delete it as needed.

## Users and tenants

Only administrators can call these endpoints.

A tenant owns a set of local port ranges. Its members can create rules only with listen ports inside those ranges. Ranges of different tenants must not overlap. A member cannot pick or change a rule's `owner`: rules they create belong to their tenant. Members may set per-rule ACLs and limits, and may use any target host.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/users` | – | `{items: User[]}` |
| `GET /api/users/{id}` | – | `User` |
| `POST /api/users` | `{username, password, role?, tenantId?}` | `201 User`. `role` defaults to `member`; members need `tenantId` |
| `PUT /api/users/{id}` | any of `{username, password, role, tenantId, disabled}` | `User`. A password change or disabling signs the user out everywhere; role and tenant changes apply to existing sessions immediately |
| `DELETE /api/users/{id}` | – | `204`; also revokes the user's tokens |
| `GET /api/tenants` | – | `{items: Tenant[]}` |
| `GET /api/tenants/{id}` | – | `Tenant` |
| `POST /api/tenants` | `{id, name, portRanges, quota}` | `201 Tenant` |
| `PUT /api/tenants/{id}` | `{name, portRanges, quota}` (full replacement) | `Tenant`. `400 validation` if existing rules of the tenant would fall outside the new ranges |
| `DELETE /api/tenants/{id}` | – | `204`; `409 conflict` while users or rules still belong to it |
| `POST /api/tenants/{id}/usage/reset` | – | `Tenant`; starts a new traffic period now, on every node |

Members read their own tenant with `GET /api/tenant`. It returns the same shape, with `users` set to 0.

Administrators cannot demote, disable or delete themselves, or remove the last enabled administrator. Any of these returns `409 conflict`.

```ts
type User = {
  id: string; username: string
  role: "admin" | "member"
  tenantId?: string
  disabled: boolean
  tokens: number             // API tokens owned
  createdAt: string
}

type Tenant = {
  id: string                 // chosen on create, same rules as rule ids
  name: string
  portRanges: [number, number][]   // inclusive local port spans
  quota: {
    maxRules?: number        // rules the tenant may own; 0 = unlimited
    monthlyBytes?: number    // up+down traffic per period across both nodes; 0 = unlimited
    resetDay?: number        // 1-28, day of month (UTC) a period starts; default 1
  }
  usageResetAt?: string      // last manual usage reset
  createdAt: string
  rules: number; users: number
  usage: { since: string; bytes: number }   // traffic in the current period
  suspended: boolean         // over its monthly traffic quota
}
```

**Quotas.**

- Creating or importing more rules than `maxRules` allows returns `409 quota_exceeded`.
- Traffic is counted per node and persisted in `dataDir/tenant-usage.json`. Paired nodes exchange their counts on every heartbeat, so the limit applies to the sum over both nodes.
- When a tenant reaches `monthlyBytes`, its rules stop and their connections are closed. Their `runtime.state` becomes `suspended`.
- They resume automatically when a new period starts, when the limit is raised, or after a usage reset.
- Enforcement checks the count every few seconds, so a tenant can exceed the limit slightly before the cut-off.

## Types

```ts
type RuleType = "tcp" | "udp"
type RuleStatus = "active" | "inactive"

type Rule = {
  id: string                 // generated on create when empty; numeric ids from old configs arrive as strings
  name: string
  type: RuleType
  status: RuleStatus         // "active" rules are started
  localHost: string          // listen address, e.g. "0.0.0.0", "::", "192.168.1.3", "self", an alias or node ID; empty = all
  localPort?: number         // single mapping ...
  targetHost: string         // IP, host name, alias, "self" or node ID
  targetPort?: number
  localPortRange?: [number, number]   // ... or a one-to-one port range; same length on both sides
  targetPortRange?: [number, number]
  remark?: string
  owner?: string             // tenant id; empty = administrators only. Forced to the caller's tenant for members;
                             // an administrator's PUT without the field keeps the current owner
  acl?: {
    mode: "allow" | "deny"   // allow: only listed sources; deny: all except listed
    cidrs: string[]          // IPs or CIDRs, IPv4/IPv6, e.g. "10.0.0.0/8", "203.0.113.7"
  }
  limits?: {
    maxConnections?: number       // concurrent TCP connections / UDP sessions for the whole rule; 0 = unlimited
    maxConnectionsPerIp?: number  // concurrent per source IP; 0 = unlimited
    bandwidth?: number            // bytes/s per direction, shared by the whole rule; 0 = unlimited
  }
}

type RuleState = "running" | "partial" | "error" | "stopped" | "suspended" | "remote"
// running: all listeners up; partial: some ports failed; error: none up; stopped: status inactive
// or, in failover mode, this node does not forward; suspended: active, but the owning tenant is over
// its traffic quota; remote: listens on the other cluster member's address and runs only there

type Counters = {
  activeConnections: number
  totalConnections: number
  bytesUp: number            // client -> target
  bytesDown: number          // target -> client
  rateUp: number             // bytes/s, 1s window
  rateDown: number
  errors: number
  rejected: number           // refused by ACL or limits
  messages?: number          // UDP datagrams forwarded (up)
}

type RuleView = Rule & {
  runtime: Counters & {
    state: RuleState
    error?: string                                     // why an active rule is not running at all (e.g. invalid legacy entry)
    listeners: number                                  // listeners currently up
    failures?: { port: number; error: string }[]      // ports that failed to start
    startedAt?: string
  }
}

type Connection = {
  id: string
  ruleId: string
  ruleName: string
  type: RuleType
  listen: string       // "0.0.0.0:3333"
  target: string       // "192.168.1.123:1234"
  client: string       // "203.0.113.7:51234"
  startedAt: string
  lastActive: string
  bytesUp: number
  bytesDown: number
}

type LogEntry = {
  seq: number                                          // monotonically increasing
  time: string
  level: "ERROR" | "WARN" | "INFO" | "DEBUG" | "TRACE"
  msg: string
  attrs?: Record<string, string>                       // e.g. ruleId, proxy, client, err
}

type MetricPoint = {
  t: number            // unix seconds, start of bucket
  up: number           // bytes during bucket
  down: number
  conns: number        // new connections/sessions during bucket
  active: number       // peak concurrent during bucket
}
```

## System

| Method & path | Response |
|---|---|
| `GET /health` | legacy health check: `200 {status:"healthy",...}` when at least one listener is up, else `503` |
| `GET /api/version` | `{version, commit, buildTime, updateChannel, updateRepo, updateSource}` |
| `GET /api/overview` | `Overview` (for members: counts and totals of their tenant only, without host details) |
| `POST /api/system/restart` | `202 {}` — re-execs the process (Unix); `501 not_supported` on Windows |

```ts
type Overview = {
  version: string; commit: string; buildTime: string
  startedAt: string; uptime: number /* seconds */
  goVersion: string; os: string; arch: string; cpus: number; goroutines: number
  memory: { sys: number; heapAlloc: number; heapInuse: number }   // bytes
  rules: { total: number; active: number; running: number; partial: number; error: number; suspended: number }
  totals: Counters                                                 // across the visible rules
  configPath: string
}
```

## Rules

| Method & path | Body | Response |
|---|---|---|
| `GET /api/rules` | – | `{items: RuleView[]}` (config order) |
| `GET /api/rules/{id}` | – | `RuleView` |
| `POST /api/rules` | `Rule` (id optional) | `201 RuleView` |
| `PUT /api/rules/{id}` | `Rule` (full replacement; `id` in body ignored) | `RuleView` |
| `DELETE /api/rules/{id}` | – | `204` |
| `POST /api/rules/{id}/enable` | – | `RuleView` |
| `POST /api/rules/{id}/disable` | – | `RuleView` (closes its listeners and live connections) |
| `POST /api/rules/{id}/restart` | – | `RuleView` (re-binds listeners, e.g. after a port conflict cleared) |
| `POST /api/rules/batch` | `{action: "enable"\|"disable"\|"delete", ids: string[]}` | `{ok: string[], failed: {id, message}[]}` |
| `GET /api/rules/export` | – | `{forward: Rule[]}` with `Content-Disposition: attachment` |
| `POST /api/rules/import` | `{forward: Rule[], mode: "merge"\|"replace"}` | `{added, updated, removed: number}` — merge upserts by id; replace drops rules not in the payload |
| `POST /api/config/reload` | – | `{added, updated, removed}` — administrators only; re-reads node settings and, in standalone mode, the versioned rules snapshot |

Members see and change only their tenant's rules. Other rules return `404`. Import with `mode: "replace"` replaces only the caller's own rules, and export contains only those.

Further errors for members:

- A listen port outside the tenant's ranges returns `400 validation` with `field: "localPort"`. The same field is used for port ranges.
- A conflict with a rule the caller cannot see returns `409 conflict` without naming that rule.

Validation failures return `400 validation` with `field` set (e.g. `"localPort"`, `"acl.cidrs[2]"`, `"localPortRange"`). Duplicate id → `409 conflict`. Listen conflicts with another active rule (same type, overlapping host:port) → `409 conflict`. A rule whose ports fail to bind at the OS level is still saved; its `runtime.state` is `error`/`partial` with `failures`.

Changes are hot-applied: editing only `name`, `remark`, `acl`, `limits` or the target keeps listeners and live connections; changing type, listen host or ports re-binds listeners (and closes that rule's connections). Every successful rule mutation is persisted to the versioned rules file atomically; cluster mode confirms a peer transaction first. Batch changes publish one snapshot for all accepted items. Replication never calls the upstream router.

## Connections

| Method & path | Response |
|---|---|
| `GET /api/connections?rule={id}` | `{items: Connection[]}` — live TCP connections and UDP sessions, newest first; `rule` optional |
| `DELETE /api/connections/{id}` | `204` / `404` |
| `DELETE /api/connections?rule={id}` | `{closed: number}` — closes all of a rule's connections (`rule` required) |

## Metrics

| Method & path | Response |
|---|---|
| `GET /api/metrics/realtime?rule={id}` | `{step: 1, points: MetricPoint[]}` — last 300 seconds at 1s resolution, for pre-filling live charts. `rule` optional (omitted = all rules) |
| `GET /api/metrics/history?range={1h\|24h\|7d\|30d}&rule={id}` | `{step: number, points: MetricPoint[]}` — `1h`/`24h` use 60s buckets, `7d`/`30d` use 3600s buckets. Zero buckets are included so the series is continuous |
| `GET /api/metrics/top?range={1h\|24h\|7d\|30d}` | `{items: {ruleId, name, up, down, conns}[]}` sorted by `up+down` desc |

History is persisted in `dataDir` and survives restarts. For members:

- `rule` must be one of their rules (otherwise `404`).
- Omitting `rule` returns the tenant's combined series.
- `top` lists only their rules.

## Live events (Server-Sent Events)

`GET /api/events` — `text/event-stream`, authenticated like any other endpoint (cookie works with `EventSource`). Sends a comment ping every 15s.

| Event | Data | When |
|---|---|---|
| `stats` | `{t: number, totals: Counters, rules: Record<ruleId, Counters & {state: RuleState}>}` | every second |
| `rules` | `{action: "created"\|"updated"\|"deleted"\|"reloaded", id?: string}` | after any rule change — the UI should refetch rule queries. Members receive `stats` for their rules only, and `rules` events about other rules without `id` |

`GET /api/logs/stream?level={error\|warn\|info\|debug\|trace}` — SSE, event `log` with a `LogEntry` per record at or above `level` (default: current log level). On connect, send nothing historical; use `GET /api/logs` for backlog. Members receive only records tagged with one of their rules (`attrs.ruleId`), here and in `GET /api/logs`.

## Logs

| Method & path | Body | Response |
|---|---|---|
| `GET /api/logs?limit={n}&level={lvl}&q={text}` | – | `{items: LogEntry[]}` oldest→newest, from an in-memory ring (last 2000 records). `limit` default 500 |
| `GET /api/log-level` | – | `{level: string, levels: string[]}` |
| `PUT /api/log-level` | `{level}` | `{level}` — administrators only; applies immediately, persisted |

## Settings

Settings, self-update, DNS, node and cluster endpoints are restricted to administrators.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/settings` | – | `Settings` |
| `PUT /api/settings` | `Partial<Settings>` (each section is replaced as a whole when present) | `{settings: Settings, restartRequired: boolean}` |

```ts
type Settings = {
  api: { host: string; port: number; enableCors: boolean }                       // restart required
  logging: { level: string; enableConsole: boolean; enableFile: boolean;
             logDir: string; maxFileSize: number; maxFiles: number }             // level live, rest restart
  update: { enabled: boolean; channel: "stable" | "dev"; checkInterval: number;  // live
            source: "github" | "proxy"; proxyBaseUrl: string; repo: string }
  dataDir: string                                                                // restart required
}
```

## Self-update (OTA)

| Method & path | Response |
|---|---|
| `GET /api/update/status` | `UpdateStatus` |
| `POST /api/update/check` | `{hasUpdate, currentVersion, latestVersion?, isPrerelease, releaseNotes?, channel}` |
| `POST /api/update/apply` | `202 {}` — optional body `{force?: boolean}`; if `state=="ready"` applies the pending binary, otherwise starts check+download(+apply on stable). `force: true` applies a ready update immediately or interrupts an existing idle wait; other states return `409`. |
| `POST /api/update/dismiss` | `204` — drops a downloaded pending update |

```ts
type UpdateStatus = {
  state: "idle" | "checking" | "downloading" | "ready" | "waiting" | "applying" | "failed"
  currentVersion: string
  latestVersion?: string
  isPrerelease: boolean
  progress?: number            // 0-100 overall
  downloadProgress?: number    // 0-100 while downloading
  error?: string
  lastCheck?: string
  releaseNotes?: string
}
```

Applying restarts the process; live connections are dropped. By default the updater enters `waiting` and waits up to 10 minutes for active connections to drain, then enters `applying`. Send `{"force":true}` to skip or interrupt that wait for either channel; the downloaded binary must already be verified. An empty body or `{"force":false}` preserves the default behavior (a duplicate non-forced apply during `waiting` returns `409`). Force applies to the current update only and does not change automatic update settings. After a restart the UI should detect `currentVersion` changed and reload the page.

## GOST Home Ingress

Administrator-only endpoints managing a supervised GOST v3 ingress (`relay+mtls` / `relay+tls`, optional `http+tls` with `probeResist: code:404`) with mandatory TLS and a fail-closed private LAN egress whitelist (`bypasses`). All GOST state, generated `gost.yaml`, and private keys are persisted atomically under `<dataDir>/gost/` with mode `0600`.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/gost/status` | – | `GostStatus` (process state, detected GOST v3 binary, certificate expiry/SHA-256 fingerprint, loopback API stats, last error) |
| `GET /api/gost/config` | – | `{config: GostConfig, detected: {cidrs, dnsServers, domains}}` |
| `PUT /api/gost/config` | `Partial<GostConfig>` | `{config, status}`. Validates TLS-only modes, non-empty private LAN CIDRs, and port conflicts; reloads smoothly with rollback on failure |
| `POST /api/gost/service/{action}` | – | `GostStatus`; `action` is `start`, `stop`, `restart`, or `reload` |
| `POST /api/gost/binary/install` | – | `{binary, status}` — downloads latest official `go-gost/gost` v3 release, verifies SHA-256 against `checksums.txt`, and installs into `<dataDir>/gost/bin/gost` |
| `POST /api/gost/cert/self-signed` | `{commonName?, hosts?, validityDays?}` | `{certificate, status}` — generates ECDSA P-256 self-signed cert and SHA-256 fingerprint |
| `POST /api/gost/cert/import` | `{certPem, keyPem}` | `{certificate, status}` — validates and imports PEM certificate chain and private key |
| `GET /api/gost/credentials` | – | `{items: GostCredential[]}` (passwords redacted) |
| `POST /api/gost/credentials` | `{username?, password?, enabled?, remark?}` | `201 {item, password}` — blank fields auto-generate strong random credentials |
| `PUT /api/gost/credentials/{id}` | `{enabled?, remark?}` | `GostCredential` |
| `POST /api/gost/credentials/{id}/rotate` | `{password?}` | `{item, password}` — rotates password and reloads GOST |
| `DELETE /api/gost/credentials/{id}` | – | `204` — revokes credential and reloads GOST |
| `POST /api/gost/credentials/{id}/export` | `{server?, port?, httpPort?, sni?, skipCertVerify?, pinFingerprint?}` | `GostFireXExport` — single-node Mihomo `gost-relay` YAML (no `name` or `forward`), optional `http+tls` form/YAML, and FireX LAN routing suggestions |
| `GET /api/gost/logs?limit={n}` | – | `{items: GostLogLine[]}` — recent sanitized GOST logs |
