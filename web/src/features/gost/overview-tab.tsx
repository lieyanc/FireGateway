import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import {
  AlertCircleIcon,
  DownloadIcon,
  PlayIcon,
  RefreshCwIcon,
  RotateCwIcon,
  SquareIcon,
} from "lucide-react"
import { toast } from "sonner"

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
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { useI18n } from "@/i18n"
import { api } from "@/lib/api"
import { toastError } from "@/lib/errors"
import { qk, useGostConfig, useGostStatus } from "@/lib/queries"
import type { GostConfig, GostMode, GostRunState } from "@/lib/types"

function stateBadgeVariant(
  state: GostRunState
): "default" | "secondary" | "destructive" | "outline" {
  switch (state) {
    case "running":
      return "default"
    case "starting":
      return "secondary"
    case "error":
      return "destructive"
    default:
      return "outline"
  }
}

export function OverviewTab() {
  const { t, fmt } = useI18n()
  const queryClient = useQueryClient()
  const statusQ = useGostStatus()
  const configQ = useGostConfig()

  const invalidateAll = () => {
    void queryClient.invalidateQueries({ queryKey: qk.gostStatus })
    void queryClient.invalidateQueries({ queryKey: qk.gostConfig })
    void queryClient.invalidateQueries({ queryKey: qk.gostLogs })
  }

  const serviceAction = useMutation({
    mutationFn: (action: "start" | "stop" | "restart" | "reload") =>
      api.gost.action(action),
    onSuccess: (_data, action) => {
      const msgKey =
        action === "start"
          ? "gost.overview.started"
          : action === "stop"
            ? "gost.overview.stopped"
            : action === "restart"
              ? "gost.overview.restarted"
              : "gost.overview.reloaded"
      toast.success(t(msgKey))
      invalidateAll()
    },
    onError: (err) => toastError(err, t),
  })

  const installBinary = useMutation({
    mutationFn: () => api.gost.installBinary(),
    onSuccess: (res) => {
      toast.success(
        t("gost.overview.binaryInstalled", {
          version: res.binary.version ?? "v3",
        })
      )
      invalidateAll()
    },
    onError: (err) => toastError(err, t),
  })

  if (statusQ.isError) {
    return (
      <QueryError
        error={statusQ.error}
        onRetry={() => void statusQ.refetch()}
      />
    )
  }
  if (configQ.isError) {
    return (
      <QueryError
        error={configQ.error}
        onRetry={() => void configQ.refetch()}
      />
    )
  }
  if (statusQ.isPending || configQ.isPending) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-44 w-full" />
        <Skeleton className="h-80 w-full" />
      </div>
    )
  }

  const st = statusQ.data
  const running = st.state === "running"
  const busy =
    serviceAction.isPending || installBinary.isPending || st.installing

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader>
          <div className="flex items-center gap-2.5">
            <CardTitle>{t("gost.overview.statusTitle")}</CardTitle>
            <Badge variant={stateBadgeVariant(st.state)}>
              {t(`gost.state.${st.state}`)}
            </Badge>
            {running && st.uptimeSeconds !== undefined && (
              <span className="text-xs text-muted-foreground">
                PID {st.pid} · {fmt.duration(st.uptimeSeconds)}
              </span>
            )}
          </div>
          <CardDescription>{t("gost.overview.statusDesc")}</CardDescription>
          <CardAction>
            <div className="flex flex-wrap gap-2">
              {!st.binary.validV3 && (
                <Button
                  size="sm"
                  onClick={() => installBinary.mutate()}
                  disabled={busy}
                >
                  <DownloadIcon data-icon="inline-start" />
                  {installBinary.isPending || st.installing
                    ? t("gost.actions.installing")
                    : t("gost.actions.installBinary")}
                </Button>
              )}
              {!running ? (
                <Button
                  size="sm"
                  onClick={() => serviceAction.mutate("start")}
                  disabled={busy || !st.binary.validV3}
                >
                  <PlayIcon data-icon="inline-start" />
                  {t("gost.actions.start")}
                </Button>
              ) : (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => serviceAction.mutate("reload")}
                    disabled={busy}
                  >
                    <RefreshCwIcon data-icon="inline-start" />
                    {t("gost.actions.reload")}
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => serviceAction.mutate("restart")}
                    disabled={busy}
                  >
                    <RotateCwIcon data-icon="inline-start" />
                    {t("gost.actions.restart")}
                  </Button>
                  <Button
                    size="sm"
                    variant="destructive"
                    onClick={() => serviceAction.mutate("stop")}
                    disabled={busy}
                  >
                    <SquareIcon data-icon="inline-start" />
                    {t("gost.actions.stop")}
                  </Button>
                </>
              )}
            </div>
          </CardAction>
        </CardHeader>
        <CardContent className="space-y-4">
          {st.lastError && (
            <Alert variant="destructive">
              <AlertCircleIcon />
              <AlertTitle>{t("common.errors.title")}</AlertTitle>
              <AlertDescription className="font-mono text-xs break-all">
                {st.lastError}
              </AlertDescription>
            </Alert>
          )}

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="rounded-lg border p-3">
              <div className="text-xs text-muted-foreground">
                {t("gost.overview.binaryLabel")}
              </div>
              <div className="mt-1 font-medium text-sm">
                {st.binary.validV3
                  ? st.binary.version
                  : t("gost.overview.binaryMissing")}
              </div>
              {st.binary.path && (
                <div className="mt-0.5 truncate font-mono text-[11px] text-muted-foreground">
                  {st.binary.path}
                </div>
              )}
            </div>

            <div className="rounded-lg border p-3">
              <div className="text-xs text-muted-foreground">
                {t("gost.overview.listenLabel")}
              </div>
              <div className="mt-1 font-mono font-medium text-sm">
                {st.listenAddr}
              </div>
              <div className="mt-0.5 text-[11px] text-muted-foreground">
                relay+{st.mode}
                {st.httpEnabled && st.httpListenAddr
                  ? ` · http+tls ${st.httpListenAddr}`
                  : ""}
              </div>
            </div>

            <div className="rounded-lg border p-3">
              <div className="text-xs text-muted-foreground">
                {t("gost.overview.certLabel")}
              </div>
              <div className="mt-1 font-medium text-sm">
                {!st.certificate.available
                  ? t("gost.overview.certMissing")
                  : st.certificate.expired
                    ? t("gost.overview.certExpired")
                    : t("gost.overview.certExpires", {
                        days: st.certificate.daysRemaining,
                      })}
              </div>
              <div className="mt-0.5 text-[11px] text-muted-foreground">
                {st.certificate.mode}
                {st.certificate.selfSigned ? " (self-signed)" : ""}
              </div>
            </div>

            <div className="rounded-lg border p-3">
              <div className="text-xs text-muted-foreground">
                {t("gost.overview.credentialsLabel")}
              </div>
              <div className="mt-1 font-medium text-sm">
                {st.credentials.enabled} / {st.credentials.total}
              </div>
              <div className="mt-0.5 text-[11px] text-muted-foreground">
                {t("gost.credentials.enabled")}
              </div>
            </div>
          </div>

          {st.stats && (
            <div className="grid gap-3 border-t pt-3 sm:grid-cols-4">
              <div>
                <div className="text-xs text-muted-foreground">
                  {t("gost.overview.currentConns")}
                </div>
                <div className="font-mono font-semibold text-base">
                  {fmt.number(st.stats.currentConns)}
                </div>
              </div>
              <div>
                <div className="text-xs text-muted-foreground">
                  {t("gost.overview.totalConns")}
                </div>
                <div className="font-mono font-semibold text-base">
                  {fmt.number(st.stats.totalConns)}
                </div>
              </div>
              <div>
                <div className="text-xs text-muted-foreground">
                  {t("gost.overview.errors")}
                </div>
                <div className="font-mono font-semibold text-base">
                  {fmt.number(st.stats.totalErrs)}
                </div>
              </div>
              <div>
                <div className="text-xs text-muted-foreground">
                  {t("gost.overview.traffic")}
                </div>
                <div className="font-mono font-semibold text-sm">
                  {fmt.bytes(st.stats.inputBytes)} /{" "}
                  {fmt.bytes(st.stats.outputBytes)}
                </div>
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      <OverviewConfigForm
        key={configQ.dataUpdatedAt}
        cfg={configQ.data.config}
        onSaved={invalidateAll}
      />
    </div>
  )
}

function OverviewConfigForm({
  cfg,
  onSaved,
}: {
  cfg: GostConfig
  onSaved: () => void
}) {
  const { t } = useI18n()
  const [mode, setMode] = React.useState<GostMode>(cfg.mode)
  const [listenHost, setListenHost] = React.useState(cfg.listenHost)
  const [listenPort, setListenPort] = React.useState(String(cfg.listenPort))
  const [nodelay, setNodelay] = React.useState(cfg.nodelay)
  const [udpBufferSize, setUdpBufferSize] = React.useState(
    String(cfg.udpBufferSize)
  )
  const [httpEnabled, setHttpEnabled] = React.useState(cfg.httpEnabled)
  const [httpListenPort, setHttpListenPort] = React.useState(
    String(cfg.httpListenPort)
  )
  const [publicHost, setPublicHost] = React.useState(cfg.publicHost ?? "")
  const [publicPort, setPublicPort] = React.useState(
    cfg.publicPort ? String(cfg.publicPort) : ""
  )
  const [httpPublicPort, setHttpPublicPort] = React.useState(
    cfg.httpPublicPort ? String(cfg.httpPublicPort) : ""
  )
  const [binaryPath, setBinaryPath] = React.useState(cfg.binaryPath ?? "")

  const saveConfig = useMutation({
    mutationFn: () =>
      api.gost.saveConfig({
        mode,
        listenHost: listenHost.trim(),
        listenPort: Number(listenPort) || 0,
        nodelay,
        udpBufferSize: Number(udpBufferSize) || 0,
        httpEnabled,
        httpListenPort: Number(httpListenPort) || 0,
        publicHost: publicHost.trim(),
        publicPort: publicPort.trim() ? Number(publicPort) || 0 : 0,
        httpPublicPort: httpPublicPort.trim() ? Number(httpPublicPort) || 0 : 0,
        binaryPath: binaryPath.trim(),
      }),
    onSuccess: () => {
      toast.success(t("gost.overview.saved"))
      onSaved()
    },
    onError: (err) => toastError(err, t),
  })

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        saveConfig.mutate()
      }}
      className="space-y-4"
    >
      <Card>
        <CardHeader>
          <CardTitle>{t("gost.overview.configTitle")}</CardTitle>
          <CardDescription>{t("gost.overview.configDesc")}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid gap-4 sm:grid-cols-3">
            <div className="space-y-1.5 sm:col-span-3">
              <Label>{t("gost.overview.modeLabel")}</Label>
              <Select
                items={{
                  mtls: t("gost.overview.modeMtls"),
                  tls: t("gost.overview.modeTls"),
                }}
                value={mode}
                onValueChange={(v) => v && setMode(v as GostMode)}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="mtls">
                    {t("gost.overview.modeMtls")}
                  </SelectItem>
                  <SelectItem value="tls">
                    {t("gost.overview.modeTls")}
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="gost-host">
                {t("gost.overview.listenHost")}
              </Label>
              <Input
                id="gost-host"
                value={listenHost}
                onChange={(e) => setListenHost(e.target.value)}
                placeholder="0.0.0.0"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="gost-port">
                {t("gost.overview.listenPort")}
              </Label>
              <Input
                id="gost-port"
                type="number"
                min={1}
                max={65535}
                value={listenPort}
                onChange={(e) => setListenPort(e.target.value)}
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="gost-udp-buf">
                {t("gost.overview.udpBufferSize")}
              </Label>
              <Input
                id="gost-udp-buf"
                type="number"
                min={512}
                max={65536}
                value={udpBufferSize}
                onChange={(e) => setUdpBufferSize(e.target.value)}
              />
            </div>
          </div>

          <div className="flex items-start justify-between gap-4 rounded-lg border p-3">
            <div className="space-y-0.5">
              <Label htmlFor="gost-nodelay">
                {t("gost.overview.nodelay")}
              </Label>
              <p className="text-xs text-muted-foreground">
                {t("gost.overview.nodelayHint")}
              </p>
            </div>
            <Switch
              id="gost-nodelay"
              checked={nodelay}
              onCheckedChange={setNodelay}
            />
          </div>

          <Separator />

          <div className="space-y-3">
            <div className="flex items-start justify-between gap-4 rounded-lg border p-3">
              <div className="space-y-0.5">
                <Label htmlFor="gost-http-enabled">
                  {t("gost.overview.httpEnabled")}
                </Label>
                <p className="text-xs text-muted-foreground">
                  {t("gost.overview.httpHint")}
                </p>
              </div>
              <Switch
                id="gost-http-enabled"
                checked={httpEnabled}
                onCheckedChange={setHttpEnabled}
              />
            </div>
            {httpEnabled && (
              <div className="max-w-xs space-y-1.5">
                <Label htmlFor="gost-http-port">
                  {t("gost.overview.httpListenPort")}
                </Label>
                <Input
                  id="gost-http-port"
                  type="number"
                  min={1}
                  max={65535}
                  value={httpListenPort}
                  onChange={(e) => setHttpListenPort(e.target.value)}
                />
              </div>
            )}
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{t("gost.overview.publicTitle")}</CardTitle>
          <CardDescription>{t("gost.overview.publicDesc")}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid gap-4 sm:grid-cols-3">
            <div className="space-y-1.5 sm:col-span-3">
              <Label htmlFor="gost-pub-host">
                {t("gost.overview.publicHost")}
              </Label>
              <Input
                id="gost-pub-host"
                value={publicHost}
                onChange={(e) => setPublicHost(e.target.value)}
                placeholder="home.example.com"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="gost-pub-port">
                {t("gost.overview.publicPort")}
              </Label>
              <Input
                id="gost-pub-port"
                type="number"
                min={1}
                max={65535}
                value={publicPort}
                onChange={(e) => setPublicPort(e.target.value)}
                placeholder={listenPort}
              />
            </div>
            {httpEnabled && (
              <div className="space-y-1.5">
                <Label htmlFor="gost-http-pub-port">
                  {t("gost.overview.httpPublicPort")}
                </Label>
                <Input
                  id="gost-http-pub-port"
                  type="number"
                  min={1}
                  max={65535}
                  value={httpPublicPort}
                  onChange={(e) => setHttpPublicPort(e.target.value)}
                  placeholder={httpListenPort}
                />
              </div>
            )}
            <div className="space-y-1.5 sm:col-span-3">
              <Label htmlFor="gost-bin-path">
                {t("gost.overview.binaryPath")}
              </Label>
              <Input
                id="gost-bin-path"
                value={binaryPath}
                onChange={(e) => setBinaryPath(e.target.value)}
                placeholder="/usr/local/bin/gost"
              />
              <p className="text-xs text-muted-foreground">
                {t("gost.overview.binaryPathHint")}
              </p>
            </div>
          </div>

          <div className="flex justify-end">
            <Button type="submit" disabled={saveConfig.isPending}>
              {saveConfig.isPending
                ? t("common.actions.saving")
                : t("common.actions.save")}
            </Button>
          </div>
        </CardContent>
      </Card>
    </form>
  )
}
