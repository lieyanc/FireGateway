// Mirrors docs/api.md. Keep in sync with the server contract.

export type ApiErrorCode =
  | "bad_request"
  | "validation"
  | "unauthorized"
  | "forbidden"
  | "not_found"
  | "conflict"
  | "quota_exceeded"
  | "rate_limited"
  | "not_initialized"
  | "already_initialized"
  | "unavailable"
  | "internal"
  | "not_supported"

export type ApiErrorBody = {
  error: ApiErrorCode | string
  message: string
  field?: string
}

// ---- Auth ----

export type Role = "admin" | "member"

export type AuthState = {
  initialized: boolean
  /** First start, or account recovery enabled with -reset-auth. */
  setupAvailable?: boolean
  authenticated: boolean
  userId?: string
  username?: string
  role?: Role
  tenantId?: string
  tenantName?: string
}

export type Account = { id: string; username: string }

export type ApiToken = {
  id: string
  name: string
  prefix: string
  createdAt: string
}

// ---- Users and tenants ----

export type User = {
  id: string
  username: string
  role: Role
  tenantId?: string
  disabled: boolean
  tokens: number
  createdAt: string
}

export type UserInput = {
  username?: string
  password?: string
  role?: Role
  tenantId?: string
  disabled?: boolean
}

/** Inclusive [from, to] span of local ports. */
export type PortRange = [number, number]

export type TenantQuota = {
  /** 0 or absent = unlimited. */
  maxRules?: number
  /** Up+down bytes per period across both nodes; 0 or absent = unlimited. */
  monthlyBytes?: number
  /** 1-28, day of month (UTC) a period starts; absent = 1. */
  resetDay?: number
}

export type TenantInput = {
  id: string
  name: string
  portRanges: PortRange[]
  quota: TenantQuota
}

export type Tenant = TenantInput & {
  usageResetAt?: string
  createdAt: string
  rules: number
  users: number
  usage: { since: string; bytes: number }
  suspended: boolean
}

// ---- Rules ----

export type RuleType = "tcp" | "udp"
export type RuleStatus = "active" | "inactive"
export type AclMode = "allow" | "deny"

export type RuleAcl = {
  mode: AclMode
  cidrs: string[]
}

export type RuleLimits = {
  maxConnections?: number
  maxConnectionsPerIp?: number
  bandwidth?: number
}

export type Rule = {
  id: string
  name: string
  type: RuleType
  status: RuleStatus
  localHost: string
  localPort?: number
  targetHost: string
  targetPort?: number
  localPortRange?: [number, number]
  targetPortRange?: [number, number]
  remark?: string
  /** Owning tenant id; empty = administrators only. */
  owner?: string
  acl?: RuleAcl
  limits?: RuleLimits
}

/** remote: the rule listens on the other cluster node's address and runs there. */
export type RuleState =
  | "running"
  | "partial"
  | "error"
  | "stopped"
  | "suspended"
  | "remote"

export type Counters = {
  activeConnections: number
  totalConnections: number
  bytesUp: number
  bytesDown: number
  rateUp: number
  rateDown: number
  errors: number
  rejected: number
  messages?: number
}

export type RuleFailure = { port: number; error: string }

export type RuleRuntime = Counters & {
  state: RuleState
  error?: string
  /** The other cluster node a "remote" rule runs on. */
  node?: string
  listeners: number
  failures?: RuleFailure[]
  startedAt?: string
}

export type RuleView = Rule & { runtime: RuleRuntime }

export type BatchAction = "enable" | "disable" | "delete"

export type BatchResult = {
  ok: string[]
  failed: { id: string; message: string }[]
}

export type ImportMode = "merge" | "replace"

/** Input format for the import parser; "json" covers FireGateway and FireProxy. */
export type ImportFormat = "auto" | "json" | "rinetd"

/** Something skipped or changed while converting; `line` for rinetd, `index` (1-based rule) for JSON. */
export type ImportWarning = {
  line?: number
  index?: number
  message: string
}

/** Converted rules awaiting review; ids may be empty (assigned on import). */
export type ImportPreview = {
  path?: string
  format: Exclude<ImportFormat, "auto">
  rules: Rule[]
  warnings: ImportWarning[]
}

export type ChangeSummary = {
  added: number
  updated: number
  removed: number
}

// ---- Connections ----

export type Connection = {
  id: string
  ruleId: string
  ruleName: string
  type: RuleType
  listen: string
  target: string
  client: string
  startedAt: string
  lastActive: string
  bytesUp: number
  bytesDown: number
}

// ---- DNS ----

export type DnsRuleRef = {
  id: string
  name: string
}

export type DnsEntry = {
  host: string
  addrs: string[]
  error?: string
  /** First lookup still in flight. */
  pending: boolean
  resolvedAt: string
  checkedAt: string
  nextAt: string
  rules: DnsRuleRef[]
}

export type DnsCache = {
  /** Seconds between refreshes of a successful answer. */
  ttl: number
  /** Seconds before a failed lookup is retried. */
  retryInterval: number
  items: DnsEntry[]
}

// ---- Logs ----

export type LogLevel = "ERROR" | "WARN" | "INFO" | "DEBUG" | "TRACE"

export type LogEntry = {
  seq: number
  time: string
  level: LogLevel
  msg: string
  attrs?: Record<string, string>
}

export type LogLevelInfo = {
  level: string
  levels: string[]
}

// ---- Metrics ----

export type MetricPoint = {
  t: number
  up: number
  down: number
  conns: number
  active: number
}

export type MetricSeries = {
  step: number
  points: MetricPoint[]
}

export type MetricRange = "1h" | "24h" | "7d" | "30d"

export type TopItem = {
  ruleId: string
  name: string
  up: number
  down: number
  conns: number
}

// ---- System ----

export type VersionInfo = {
  version: string
  commit: string
  buildTime: string
  updateChannel: string
  updateRepo: string
  updateSource: string
}

/** Host fields are only sent to administrators. */
export type Overview = {
  version: string
  commit: string
  buildTime: string
  startedAt: string
  uptime: number
  goVersion?: string
  os?: string
  arch?: string
  cpus?: number
  goroutines?: number
  memory?: { sys: number; heapAlloc: number; heapInuse: number }
  rules: {
    total: number
    active: number
    running: number
    partial: number
    error: number
    suspended?: number
    remote?: number
  }
  totals: Counters
  configPath?: string
}

// ---- Settings ----

export type UpdateChannel = "stable" | "dev"
export type UpdateSource = "github" | "proxy"

export type Settings = {
  api: { host: string; port: number; enableCors: boolean }
  logging: {
    level: string
    enableConsole: boolean
    enableFile: boolean
    logDir: string
    maxFileSize: number
    maxFiles: number
  }
  update: {
    enabled: boolean
    channel: UpdateChannel
    checkInterval: number
    source: UpdateSource
    proxyBaseUrl: string
    repo: string
  }
  dataDir: string
}

export type SettingsUpdateResult = {
  settings: Settings
  restartRequired: boolean
}

// ---- Update ----

export type UpdateState =
  | "idle"
  | "checking"
  | "downloading"
  | "ready"
  | "waiting"
  | "applying"
  | "failed"

export type UpdateStatus = {
  state: UpdateState
  currentVersion: string
  latestVersion?: string
  isPrerelease: boolean
  progress?: number
  downloadProgress?: number
  error?: string
  lastCheck?: string
  releaseNotes?: string
}

export type UpdateCheckResult = {
  hasUpdate: boolean
  currentVersion: string
  latestVersion?: string
  isPrerelease: boolean
  releaseNotes?: string
  channel: string
}

// ---- Live events ----

export type RuleStats = Counters & { state: RuleState }

export type StatsEvent = {
  t: number
  totals: Counters
  rules: Record<string, RuleStats>
}

export type RulesEvent = {
  action: "created" | "updated" | "deleted" | "reloaded"
  id?: string
}

// ---- Cluster ----

/** failover: the router sends traffic to one node; active: both forward. */
export type ClusterMode = "failover" | "active"

export type ClusterConnection = {
  id: string
  peerId: string
  peerPort: number
  peerToken: string
  mode: ClusterMode
  /** Node that takes the router's ingress first; failover mode only. */
  primary: string
  address: string
  peerAddress: string
  routerUrl: string
  username: string
  password: string
  caFile?: string
  redirects: string[]
  pollInterval: number
  failoverAfter: number
}
export type ClusterConnectionInput = {
  nodeId: string
  cluster: ClusterConnection | null
}
export type ClusterConnectionInfo = ClusterConnectionInput & {
  peerTokenConfigured: boolean
  routerPasswordConfigured: boolean
  restartRequired: boolean
  /** Node ID, cluster ID and peer ID are fixed while the cluster runs. */
  identityLocked: boolean
}

/** How one shared rule resolves on this node. */
export type RulePlacement = {
  id: string
  localHost: string
  targetHost: string
  /** The other node the rule runs on instead of this one. */
  node?: string
  error?: string
}
export type NodeInfo = {
  id: string
  addresses: string[]
  rules: RulePlacement[]
  /** Rules with per-node overrides of earlier releases; no longer applied. */
  legacyOverrides: string[]
  rulesFile: string
}

export type ClusterRole = "primary" | "backup" | "active" | "standalone"
export type ClusterSync =
  | "synced"
  | "syncing"
  | "offline"
  | "error"
  | "standalone"
export type ClusterIssue = { code: string; message?: string }
export type ClusterStatus = {
  enabled: boolean
  nodeId: string
  peerId?: string
  clusterId?: string
  mode: ClusterMode | "standalone"
  /** Configured preferred node; failover mode only. */
  primary?: string
  role: ClusterRole
  /** This node forwards new connections. */
  serving: boolean
  /** Every active rule that runs here is bound. */
  ready: boolean
  sync: ClusterSync
  peer: {
    state: "online" | "offline" | "error" | "unknown"
    role?: "primary" | "backup" | "active"
    ready: boolean
    serving: boolean
  }
  ingress: {
    /** "none" in active mode and standalone. */
    state: "observed" | "switching" | "unavailable" | "unknown" | "none"
    /** Node id the router points at; absent when the address is unknown. */
    owner?: string
    address?: string
  }
  issues: ClusterIssue[]
  details: {
    revision: number
    checksum: string
    peerChecksum?: string
    digest?: string
    peerDigest?: string
    epoch: number
    peerEpoch: number
    lastSync?: string
  }
}

// ---- Aliases ----

export type AliasNode = { id: string; address?: string; self: boolean }

export type AliasInput = {
  address?: string
  /** Address per node ID; nodes without one use `address`. */
  nodes?: Record<string, string>
  remark?: string
}

export type AliasView = AliasInput & {
  name: string
  /** What the name stands for on each node. */
  resolved: Record<string, string>
  /** Nodes where the name cannot be resolved. */
  errors?: Record<string, string>
  /** A rule or alias that refers to this one. */
  usedBy?: string
}

export type AliasList = {
  nodes: AliasNode[]
  builtin: AliasView[]
  items: AliasView[]
}

// ---- GOST Ingress ----

export type GostMode = "mtls" | "tls"
export type GostTLSMode = "self-signed" | "imported" | "external"
export type GostTLSVersion = "VersionTLS12" | "VersionTLS13"
export type GostRunState = "stopped" | "starting" | "running" | "error"

export type GostTLSConfig = {
  mode: GostTLSMode
  certFile?: string
  keyFile?: string
  sni?: string
  minVersion: GostTLSVersion
}

export type GostACLConfig = {
  cidrs: string[]
  domains: string[]
  blockLoopback: boolean
  bypassResolved: boolean
}

export type GostConfig = {
  enabled: boolean
  binaryPath?: string
  mode: GostMode
  listenHost: string
  listenPort: number
  nodelay: boolean
  udpBufferSize: number
  httpEnabled: boolean
  httpListenPort: number
  publicHost?: string
  publicPort?: number
  httpPublicPort?: number
  tls: GostTLSConfig
  acl: GostACLConfig
}

export type GostConfigPatch = Partial<Omit<GostConfig, "tls" | "acl">> & {
  tls?: Partial<GostTLSConfig>
  acl?: Partial<GostACLConfig>
}

export type GostNetworkHints = {
  cidrs: string[]
  dnsServers: string[]
  domains: string[]
}

export type GostBinaryInfo = {
  found: boolean
  path?: string
  version?: string
  major?: number
  validV3: boolean
  managed: boolean
  error?: string
}

export type GostCertInfo = {
  available: boolean
  mode: GostTLSMode
  certFile?: string
  keyFile?: string
  subject?: string
  issuer?: string
  dnsNames?: string[]
  ipAddresses?: string[]
  notBefore?: string
  notAfter?: string
  daysRemaining: number
  expired: boolean
  selfSigned: boolean
  fingerprint?: string
  error?: string
}

export type GostServiceRuntimeStats = {
  state: string
  totalConns: number
  currentConns: number
  totalErrs: number
  inputBytes: number
  outputBytes: number
}

export type GostStatsSnapshot = {
  services?: Record<string, GostServiceRuntimeStats>
  totalConns: number
  currentConns: number
  totalErrs: number
  inputBytes: number
  outputBytes: number
}

export type GostStatus = {
  enabled: boolean
  state: GostRunState
  pid?: number
  startedAt?: string
  uptimeSeconds?: number
  mode: GostMode
  listenAddr: string
  httpEnabled: boolean
  httpListenAddr?: string
  binary: GostBinaryInfo
  certificate: GostCertInfo
  stats?: GostStatsSnapshot
  credentials: { total: number; enabled: number }
  lastError?: string
  configFile: string
  installing: boolean
}

export type GostCredential = {
  id: string
  username: string
  passwordSet: boolean
  enabled: boolean
  remark?: string
  createdAt: string
  updatedAt: string
  rotatedAt?: string
}

export type GostCredentialInput = {
  username?: string
  password?: string
  enabled?: boolean
  remark?: string
}

export type GostCredentialSecretResult = {
  item: GostCredential
  password: string
}

export type GostExportOptions = {
  server?: string
  port?: number
  httpPort?: number
  sni?: string
  skipCertVerify?: boolean
  pinFingerprint?: boolean
}

export type GostHTTPProxyForm = {
  server: string
  port: number
  username: string
  password: string
  tls: boolean
  sni?: string
  fingerprint?: string
  skipCertVerify: boolean
}

export type GostFireXExport = {
  credentialId: string
  username: string
  password: string
  mode: GostMode
  relayYaml: string
  httpForm?: GostHTTPProxyForm
  httpYaml?: string
  routing: {
    cidrs: string[]
    dnsServers: string[]
    domains: string[]
    rulesText: string
  }
  warnings?: string[]
  warningCodes?: string[]
  certPinned: boolean
  certSelfSigned: boolean
}

export type GostLogLine = {
  seq: number
  time: string
  stream: "stdout" | "stderr" | "system"
  line: string
}
