import * as React from "react"
import { Link } from "react-router"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  ChevronDownIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  InfoIcon,
  TriangleAlertIcon,
} from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/common/confirm-dialog"
import { QueryError } from "@/components/common/query-state"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { useI18n, type MessageKey } from "@/i18n"
import { api } from "@/lib/api"
import { toastError } from "@/lib/errors"
import { qk, useRules } from "@/lib/queries"
import type {
  ClusterIssue,
  ClusterStatus,
  ClusterSync,
  NodeInfo,
  RulePlacement,
  RuleView,
} from "@/lib/types"
import { cn } from "@/lib/utils"
import { ClusterConnectionSettings } from "@/features/settings/cluster-connection"
import { formatListen, formatTarget } from "@/features/rules/utils"

export function ClusterTab() {
  const status = useQuery({
    queryKey: qk.cluster,
    queryFn: api.cluster.status,
    refetchInterval: 2000,
  })
  return (
    <div className="flex flex-col gap-4">
      {status.isError ? (
        <QueryError
          error={status.error}
          onRetry={() => void status.refetch()}
        />
      ) : !status.data ? (
        <Skeleton className="h-64" />
      ) : (
        <>
          <StatusCard state={status.data} />
          {status.data.enabled && status.data.mode === "failover" && (
            <SwitchoverCard state={status.data} />
          )}
        </>
      )}
      <NodeRules />
      <ClusterConnectionSettings />
    </div>
  )
}

// ---- Status ----

function StatusCard({ state }: { state: ClusterStatus }) {
  const { t } = useI18n()
  const issues = state.issues ?? []
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cluster.title")}</CardTitle>
        <CardDescription>{t(`cluster.modeHint_${state.mode}`)}</CardDescription>
        <CardAction className="flex flex-wrap justify-end gap-1.5">
          <Badge variant={state.enabled ? "default" : "secondary"}>
            {t(`cluster.mode_${state.mode}`)}
          </Badge>
          {state.enabled && <SyncBadge sync={state.sync} />}
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {state.enabled ? (
          <>
            <NodeTiles state={state} />
            {state.mode === "failover" && <RouterTarget state={state} />}
            <Issues issues={issues} />
          </>
        ) : (
          <>
            <Alert>
              <InfoIcon />
              <AlertDescription>{t("cluster.standaloneHint")}</AlertDescription>
            </Alert>
            {issues.length > 0 && <Issues issues={issues} />}
          </>
        )}
        <Details state={state} />
      </CardContent>
    </Card>
  )
}

const SYNC_VARIANT: Record<
  ClusterSync,
  "success" | "secondary" | "warning" | "destructive"
> = {
  synced: "success",
  syncing: "secondary",
  offline: "warning",
  error: "destructive",
  standalone: "secondary",
}

function SyncBadge({ sync }: { sync: ClusterSync }) {
  const { t } = useI18n()
  return (
    <Badge variant={SYNC_VARIANT[sync] ?? "secondary"}>
      {t("cluster.syncLabel")}: {t(`cluster.sync_${sync}`)}
    </Badge>
  )
}

type TileState = "serving" | "standby" | "offline" | "error" | "unknown"

const TILE_STATE_CLASS: Record<TileState, string> = {
  serving: "text-success",
  standby: "text-foreground",
  offline: "text-destructive",
  error: "text-destructive",
  unknown: "text-muted-foreground",
}

function NodeTiles({ state }: { state: ClusterStatus }) {
  const { t } = useI18n()
  const peerState: TileState =
    state.peer.state === "online"
      ? state.peer.serving
        ? "serving"
        : "standby"
      : state.peer.state === "offline" || state.peer.state === "error"
        ? state.peer.state
        : "unknown"
  const preferred = (id?: string) =>
    state.mode === "failover" && Boolean(id) && id === state.primary
  return (
    <div className="grid gap-3 sm:grid-cols-2">
      <NodeTile
        label={t("cluster.thisNode")}
        id={state.nodeId}
        role={state.role === "standalone" ? undefined : state.role}
        preferred={preferred(state.nodeId)}
        state={state.serving ? "serving" : "standby"}
        notReady={!state.ready}
      />
      <NodeTile
        label={t("cluster.peerNode")}
        id={state.peerId}
        role={state.peer.role}
        preferred={preferred(state.peerId)}
        state={peerState}
        notReady={state.peer.state === "online" && !state.peer.ready}
      />
    </div>
  )
}

function NodeTile({
  label,
  id,
  role,
  preferred,
  state,
  notReady,
}: {
  label: string
  id?: string
  role?: "primary" | "backup" | "active"
  preferred: boolean
  state: TileState
  notReady: boolean
}) {
  const { t } = useI18n()
  return (
    <div
      className={cn(
        "flex flex-col gap-2 rounded-lg border p-3",
        state === "serving" &&
          "border-success bg-success/5 ring-1 ring-success/30"
      )}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm text-muted-foreground">{label}</span>
        {role ? (
          <Badge variant={role === "backup" ? "secondary" : "default"}>
            {t(`cluster.${role}`)}
          </Badge>
        ) : (
          <Badge variant="outline">{t("cluster.roleUnknown")}</Badge>
        )}
      </div>
      <div className="flex flex-wrap items-baseline gap-x-2">
        <span className="font-mono font-medium break-all">{id || "—"}</span>
        {preferred && (
          <span className="text-xs text-muted-foreground">
            {t("cluster.preferred")}
          </span>
        )}
      </div>
      <span className="text-sm font-medium">
        <span className={TILE_STATE_CLASS[state]}>
          {t(`cluster.state_${state}`)}
        </span>
        {notReady && (
          <span className="text-warning"> · {t("cluster.notReady")}</span>
        )}
      </span>
    </div>
  )
}

function RouterTarget({ state }: { state: ClusterStatus }) {
  const { t } = useI18n()
  const { ingress } = state
  let target: React.ReactNode
  if (ingress.state === "switching") target = t("cluster.routerSwitching")
  else if (ingress.state === "unavailable")
    target = (
      <span className="text-destructive">{t("cluster.routerUnavailable")}</span>
    )
  else if (ingress.state === "observed" && ingress.owner)
    target = (
      <span className="font-mono">
        {ingress.owner === state.nodeId
          ? `${t("cluster.thisNode")} (${ingress.owner})`
          : ingress.owner === state.peerId
            ? `${t("cluster.peerNode")} (${ingress.owner})`
            : ingress.owner}
      </span>
    )
  else if (ingress.state === "observed")
    target = (
      <span className="text-warning">{t("cluster.routerUnknownAddress")}</span>
    )
  else target = t("cluster.routerUnknown")
  return (
    <p className="text-sm">
      <span className="text-muted-foreground">{t("cluster.router")}: </span>
      {target}
      {ingress.address && (
        <span className="ml-2 font-mono text-muted-foreground">
          {ingress.address}
        </span>
      )}
    </p>
  )
}

const ISSUE_CODES = [
  "peer_offline",
  "peer_error",
  "sync_error",
  "not_ready",
  "peer_not_ready",
  "router_unavailable",
  "ingress_error",
  "ingress_unknown",
  "ingress_elsewhere",
  "rule_problem",
  "legacy_overrides",
] as const
type IssueCode = (typeof ISSUE_CODES)[number]
const SEVERE = new Set<string>([
  "peer_offline",
  "peer_error",
  "sync_error",
  "not_ready",
  "ingress_error",
])
/** Issues whose message is prose rather than an identifier or raw error. */
const PROSE = new Set<string>(["rule_problem"])

function isKnownIssue(code: string): code is IssueCode {
  return (ISSUE_CODES as readonly string[]).includes(code)
}

function Issues({ issues }: { issues: ClusterIssue[] }) {
  const { t } = useI18n()
  if (!issues.length)
    return (
      <Alert>
        <CircleCheckIcon className="text-success" />
        <AlertTitle className="text-success">{t("cluster.healthy")}</AlertTitle>
        <AlertDescription>{t("cluster.healthyHint")}</AlertDescription>
      </Alert>
    )
  return (
    <div className="flex flex-col gap-2">
      <p className="text-sm font-medium">{t("cluster.issuesTitle")}</p>
      {issues.map((issue, index) => {
        const code = isKnownIssue(issue.code) ? issue.code : null
        const severe = SEVERE.has(issue.code)
        const title: MessageKey = code
          ? `cluster.issue_${code}`
          : "cluster.issue_unknown"
        return (
          <Alert
            key={`${issue.code}-${index}`}
            variant={severe ? "destructive" : "default"}
          >
            {severe ? (
              <CircleAlertIcon />
            ) : (
              <TriangleAlertIcon className="text-warning" />
            )}
            <AlertTitle>
              {t(title)}
              {!code && <span className="ml-1 font-mono">({issue.code})</span>}
            </AlertTitle>
            <AlertDescription>
              {issue.message && (
                <p
                  className={cn(
                    "break-all",
                    PROSE.has(issue.code)
                      ? "text-foreground"
                      : "font-mono text-xs"
                  )}
                >
                  {issue.message}
                </p>
              )}
              {code && <p>{t(`cluster.issueHint_${code}`)}</p>}
            </AlertDescription>
          </Alert>
        )
      })}
    </div>
  )
}

function Details({ state }: { state: ClusterStatus }) {
  const { t, fmt } = useI18n()
  const d = state.details
  const peer = state.enabled
  const short = (value?: string) =>
    value ? <span title={value}>{value.slice(0, 12)}</span> : "—"
  const rows: [string, React.ReactNode, React.ReactNode][] = [
    [t("cluster.revision"), d.revision ?? "—", null],
    [t("cluster.checksum"), short(d.checksum), short(d.peerChecksum)],
  ]
  if (peer) {
    rows.push([t("cluster.digest"), short(d.digest), short(d.peerDigest)])
    if (state.mode === "failover")
      rows.push([t("cluster.epoch"), d.epoch, d.peerEpoch])
  }
  return (
    <Collapsible>
      <CollapsibleTrigger
        render={<Button variant="ghost" size="sm" className="group w-fit" />}
      >
        {t("cluster.details")}
        <ChevronDownIcon
          data-icon="inline-end"
          className="transition-transform group-data-panel-open:rotate-180"
        />
      </CollapsibleTrigger>
      <CollapsibleContent className="pt-2">
        <dl
          className={cn(
            "grid gap-x-4 gap-y-1 text-sm",
            peer ? "grid-cols-[auto_1fr_1fr]" : "grid-cols-[auto_1fr]"
          )}
        >
          {peer && (
            <>
              <span />
              <dt className="text-muted-foreground">{t("cluster.local")}</dt>
              <dt className="text-muted-foreground">{t("cluster.remote")}</dt>
            </>
          )}
          {rows.map(([label, local, remote]) => (
            <React.Fragment key={label}>
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="font-mono break-all">{local}</dd>
              {peer && <dd className="font-mono break-all">{remote ?? ""}</dd>}
            </React.Fragment>
          ))}
        </dl>
        {peer && (
          <dl className="mt-2 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
            {state.clusterId && (
              <>
                <dt className="text-muted-foreground">
                  {t("cluster.clusterId")}
                </dt>
                <dd className="font-mono break-all">{state.clusterId}</dd>
              </>
            )}
            {state.mode === "failover" && (
              <>
                <dt className="text-muted-foreground">
                  {t("cluster.preferredPrimary")}
                </dt>
                <dd className="font-mono break-all">{state.primary || "—"}</dd>
              </>
            )}
            <dt className="text-muted-foreground">{t("cluster.lastSync")}</dt>
            <dd>{d.lastSync ? fmt.dateTime(d.lastSync) : "—"}</dd>
          </dl>
        )}
      </CollapsibleContent>
    </Collapsible>
  )
}

// ---- Switchover (failover mode) ----

function SwitchoverCard({ state }: { state: ClusterStatus }) {
  const { t } = useI18n()
  const queryClient = useQueryClient()
  const [target, setTarget] = React.useState<string | null>(null)
  const switchover = useMutation({
    mutationFn: api.cluster.switchover,
    onSuccess: (data, node) => {
      queryClient.setQueryData(qk.cluster, data)
      void queryClient.invalidateQueries({ queryKey: qk.cluster })
      toast.success(t("cluster.switchDone", { node }))
    },
    onError: (error) => toastError(error, t),
  })
  // This node owns ingress once it is primary and the router points here.
  const showLocal = state.role !== "primary" || !state.serving
  const showPeer = Boolean(state.peerId) && state.peer.role !== "primary"
  const peerOnline = state.peer.state === "online"
  const busy = switchover.isPending
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cluster.switchTitle")}</CardTitle>
        <CardDescription>{t("cluster.switchHint")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          {showLocal && (
            <Button disabled={busy} onClick={() => setTarget(state.nodeId)}>
              {t("cluster.switchToLocal")}
            </Button>
          )}
          {showPeer && (
            <Button
              variant={showLocal ? "outline" : "default"}
              disabled={busy || !peerOnline}
              onClick={() => setTarget(state.peerId ?? null)}
            >
              {t("cluster.switchToPeer")}
            </Button>
          )}
          {busy && <Spinner />}
        </div>
        {showPeer && !peerOnline && (
          <p className="text-sm text-muted-foreground">
            {t("cluster.switchNeedsPeer")}
          </p>
        )}
      </CardContent>
      <ConfirmDialog
        open={target !== null}
        onOpenChange={(open) => !open && setTarget(null)}
        title={t("cluster.switchConfirmTitle", { node: target ?? "" })}
        description={t("cluster.switchConfirmDescription", {
          node: target ?? "",
        })}
        confirmLabel={t("cluster.switchConfirm")}
        destructive={false}
        onConfirm={() => target && switchover.mutateAsync(target)}
      />
    </Card>
  )
}

// ---- How the shared rules resolve on this node ----

function NodeRules() {
  const node = useQuery({
    queryKey: qk.node,
    queryFn: api.node.get,
    refetchInterval: 10_000,
  })
  const rules = useRules()
  if (node.isError)
    return <QueryError error={node.error} onRetry={() => void node.refetch()} />
  if (!node.data) return <Skeleton className="h-40" />
  return (
    <>
      {node.data.legacyOverrides.length > 0 && (
        <LegacyOverrides ids={node.data.legacyOverrides} />
      )}
      <PlacementCard info={node.data} rules={rules.data ?? []} />
    </>
  )
}

function LegacyOverrides({ ids }: { ids: string[] }) {
  const { t } = useI18n()
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = React.useState(false)
  const clear = useMutation({
    mutationFn: api.node.clearOverrides,
    onSuccess: (data) => {
      queryClient.setQueryData<NodeInfo>(qk.node, data)
      void queryClient.invalidateQueries({ queryKey: qk.cluster })
      toast.success(t("cluster.legacyCleared"))
    },
    onError: (error) => toastError(error, t),
  })
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning" />
      <AlertTitle>{t("cluster.legacyTitle")}</AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-2">
        <span>{t("cluster.legacyHint")}</span>
        <span className="flex flex-wrap gap-1.5">
          {ids.map((id) => (
            <Badge
              key={id}
              variant="outline"
              className="font-mono"
              render={<Link to={`/rules/${encodeURIComponent(id)}`} />}
            >
              {id}
            </Badge>
          ))}
        </span>
        <Button
          size="sm"
          variant="outline"
          disabled={clear.isPending}
          onClick={() => setConfirming(true)}
        >
          {t("cluster.legacyClear")}
        </Button>
      </AlertDescription>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t("cluster.legacyConfirmTitle")}
        description={t("cluster.legacyConfirmDescription", {
          ids: ids.join(", "),
        })}
        confirmLabel={t("cluster.legacyClear")}
        onConfirm={() => clear.mutateAsync()}
      />
    </Alert>
  )
}

function PlacementCard({ info, rules }: { info: NodeInfo; rules: RuleView[] }) {
  const { t } = useI18n()
  const byId = new Map(rules.map((rule) => [rule.id, rule]))
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cluster.placement")}</CardTitle>
        <CardDescription>{t("cluster.placementHint")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <p className="text-sm text-muted-foreground">
          {t("cluster.addresses")}:{" "}
          <span className="font-mono break-all">
            {info.addresses.join(", ") || "—"}
          </span>
        </p>
        {info.rules.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            {t("cluster.noRules")}
          </p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead>{t("cluster.colRule")}</TableHead>
                <TableHead>{t("cluster.colListen")}</TableHead>
                <TableHead>{t("cluster.colTarget")}</TableHead>
                <TableHead>{t("cluster.colWhere")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {info.rules.map((placement) => (
                <PlacementRow
                  key={placement.id}
                  placement={placement}
                  rule={byId.get(placement.id)}
                />
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  )
}

function PlacementRow({
  placement,
  rule,
}: {
  placement: RulePlacement
  rule?: RuleView
}) {
  const { t } = useI18n()
  const resolved = rule && {
    ...rule,
    localHost: placement.localHost,
    targetHost: placement.targetHost,
  }
  // Shows the shared value under the effective one when they differ, e.g.
  // an alias and the address it stands for here.
  const address = (text: string, effective: string, shared?: string) => (
    <div className="flex flex-col font-mono text-xs">
      <span className="break-all">{text}</span>
      {shared && shared !== effective && (
        <span className="break-all text-muted-foreground">{shared}</span>
      )}
    </div>
  )
  return (
    <TableRow>
      <TableCell className="max-w-48 align-top">
        <Link
          to={`/rules/${encodeURIComponent(placement.id)}`}
          className="block truncate font-medium underline-offset-4 hover:underline"
        >
          {rule?.name || placement.id}
        </Link>
        {rule?.name && (
          <span className="block truncate font-mono text-xs text-muted-foreground">
            {placement.id}
          </span>
        )}
      </TableCell>
      <TableCell className="align-top">
        {address(
          resolved ? formatListen(resolved) : placement.localHost,
          placement.localHost,
          rule?.localHost
        )}
      </TableCell>
      <TableCell className="align-top">
        {address(
          resolved ? formatTarget(resolved) : placement.targetHost,
          placement.targetHost,
          rule?.targetHost
        )}
      </TableCell>
      <TableCell className="align-top">
        <div className="flex flex-col items-start gap-1">
          {placement.error ? (
            <>
              <Badge variant="destructive">{t("cluster.cannotRun")}</Badge>
              <span className="text-xs break-all text-destructive">
                {placement.error}
              </span>
            </>
          ) : placement.node ? (
            <Badge variant="secondary">
              {t("cluster.runsOn", { node: placement.node })}
            </Badge>
          ) : (
            <Badge variant="success">{t("cluster.here")}</Badge>
          )}
          {rule?.status === "inactive" && (
            <span className="text-xs text-muted-foreground">
              {t("cluster.disabled")}
            </span>
          )}
        </div>
      </TableCell>
    </TableRow>
  )
}
