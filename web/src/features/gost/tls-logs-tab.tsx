import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { RefreshCwIcon, ShieldIcon, UploadIcon } from "lucide-react"
import { toast } from "sonner"

import { CopyButton } from "@/components/common/copy-button"
import { QueryError } from "@/components/common/query-state"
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
import { ScrollArea } from "@/components/ui/scroll-area"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { useI18n } from "@/i18n"
import { api } from "@/lib/api"
import { toastError } from "@/lib/errors"
import { qk, useGostConfig, useGostLogs, useGostStatus } from "@/lib/queries"
import type {
  GostCertInfo,
  GostConfig,
  GostTLSMode,
  GostTLSVersion,
} from "@/lib/types"

export function TlsLogsTab() {
  const { t, fmt } = useI18n()
  const queryClient = useQueryClient()
  const statusQ = useGostStatus()
  const configQ = useGostConfig()
  const logsQ = useGostLogs()

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: qk.gostStatus })
    void queryClient.invalidateQueries({ queryKey: qk.gostConfig })
    void queryClient.invalidateQueries({ queryKey: qk.gostLogs })
  }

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
    return <Skeleton className="h-80 w-full" />
  }

  const logItems = logsQ.data ?? []

  return (
    <div className="space-y-4">
      <TlsEditorCard
        key={configQ.dataUpdatedAt}
        cfg={configQ.data.config}
        cert={statusQ.data.certificate}
        onChanged={invalidate}
      />

      <Card>
        <CardHeader>
          <CardTitle>{t("gost.tls.logsTitle")}</CardTitle>
          <CardDescription>{t("gost.tls.logsDesc")}</CardDescription>
          <CardAction>
            <Button
              size="sm"
              variant="outline"
              onClick={() => void logsQ.refetch()}
              disabled={logsQ.isFetching}
            >
              <RefreshCwIcon data-icon="inline-start" />
              {t("common.actions.refresh")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent>
          {logItems.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              {t("gost.tls.logsEmpty")}
            </p>
          ) : (
            <ScrollArea className="h-72 rounded-lg border bg-muted/30 p-3">
              <div className="space-y-1 font-mono text-xs">
                {logItems.map((entry) => (
                  <div key={entry.seq} className="break-all leading-relaxed">
                    <span className="mr-2 text-muted-foreground">
                      {fmt.time(entry.time)}
                    </span>
                    <span className="mr-2 text-muted-foreground">
                      [{entry.stream}]
                    </span>
                    <span>{entry.line}</span>
                  </div>
                ))}
              </div>
            </ScrollArea>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

function TlsEditorCard({
  cfg,
  cert,
  onChanged,
}: {
  cfg: GostConfig
  cert: GostCertInfo
  onChanged: () => void
}) {
  const { t, fmt } = useI18n()
  const [tlsMode, setTlsMode] = React.useState<GostTLSMode>(cfg.tls.mode)
  const [certFile, setCertFile] = React.useState(cfg.tls.certFile ?? "")
  const [keyFile, setKeyFile] = React.useState(cfg.tls.keyFile ?? "")
  const [sni, setSni] = React.useState(cfg.tls.sni ?? "")
  const [minVersion, setMinVersion] = React.useState<GostTLSVersion>(
    cfg.tls.minVersion
  )

  const [selfCN, setSelfCN] = React.useState(cfg.publicHost ?? "")
  const [selfDays, setSelfDays] = React.useState("3650")
  const [certPem, setCertPem] = React.useState("")
  const [keyPem, setKeyPem] = React.useState("")

  const saveTLS = useMutation({
    mutationFn: () =>
      api.gost.saveConfig({
        tls: {
          mode: tlsMode,
          certFile: certFile.trim() || undefined,
          keyFile: keyFile.trim() || undefined,
          sni: sni.trim() || undefined,
          minVersion,
        },
      }),
    onSuccess: () => {
      toast.success(t("gost.overview.saved"))
      onChanged()
    },
    onError: (err) => toastError(err, t),
  })

  const genCert = useMutation({
    mutationFn: () =>
      api.gost.generateSelfSigned({
        commonName: selfCN.trim() || undefined,
        hosts: selfCN.trim() ? [selfCN.trim()] : undefined,
        validityDays: Number(selfDays) || 3650,
      }),
    onSuccess: () => {
      toast.success(t("gost.tls.generated"))
      onChanged()
    },
    onError: (err) => toastError(err, t),
  })

  const importCert = useMutation({
    mutationFn: () =>
      api.gost.importCert({
        certPem,
        keyPem,
      }),
    onSuccess: () => {
      toast.success(t("gost.tls.imported"))
      setCertPem("")
      setKeyPem("")
      onChanged()
    },
    onError: (err) => toastError(err, t),
  })

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("gost.tls.title")}</CardTitle>
        <CardDescription>{t("gost.tls.description")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {cert.available && (
          <div className="space-y-2 rounded-lg border bg-muted/30 p-3 text-xs">
            <div className="grid gap-2 sm:grid-cols-2">
              <div>
                <span className="text-muted-foreground">
                  {t("gost.tls.subject")}:{" "}
                </span>
                <span className="font-mono">{cert.subject}</span>
              </div>
              <div>
                <span className="text-muted-foreground">
                  {t("gost.tls.validUntil")}:{" "}
                </span>
                <span className="font-mono">
                  {cert.notAfter ? fmt.dateTime(cert.notAfter) : "—"}{" "}
                </span>
                <Badge
                  variant={cert.expired ? "destructive" : "secondary"}
                  className="ml-1"
                >
                  {cert.expired
                    ? t("gost.overview.certExpired")
                    : t("gost.overview.certExpires", {
                        days: cert.daysRemaining,
                      })}
                </Badge>
              </div>
              {((cert.dnsNames?.length ?? 0) > 0 ||
                (cert.ipAddresses?.length ?? 0) > 0) && (
                <div className="sm:col-span-2">
                  <span className="text-muted-foreground">
                    {t("gost.tls.sans")}:{" "}
                  </span>
                  <span className="font-mono">
                    {[
                      ...(cert.dnsNames ?? []),
                      ...(cert.ipAddresses ?? []),
                    ].join(", ")}
                  </span>
                </div>
              )}
            </div>
            {cert.fingerprint && (
              <div className="flex items-center justify-between gap-2 border-t pt-2">
                <div className="min-w-0">
                  <div className="text-[11px] text-muted-foreground">
                    {t("gost.tls.fingerprint")}
                  </div>
                  <div className="truncate font-mono text-xs">
                    {cert.fingerprint}
                  </div>
                </div>
                <CopyButton value={cert.fingerprint} size="icon-sm" />
              </div>
            )}
          </div>
        )}

        <div className="grid gap-4 sm:grid-cols-3">
          <div className="space-y-1.5">
            <Label>{t("gost.tls.modeLabel")}</Label>
            <Select
              items={{
                "self-signed": t("gost.tls.modeSelfSigned"),
                imported: t("gost.tls.modeImported"),
                external: t("gost.tls.modeExternal"),
              }}
              value={tlsMode}
              onValueChange={(v) => v && setTlsMode(v as GostTLSMode)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="self-signed">
                  {t("gost.tls.modeSelfSigned")}
                </SelectItem>
                <SelectItem value="imported">
                  {t("gost.tls.modeImported")}
                </SelectItem>
                <SelectItem value="external">
                  {t("gost.tls.modeExternal")}
                </SelectItem>
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-1.5">
            <Label>{t("gost.tls.minVersion")}</Label>
            <Select
              items={{
                VersionTLS12: "TLS 1.2+",
                VersionTLS13: "TLS 1.3 only",
              }}
              value={minVersion}
              onValueChange={(v) => v && setMinVersion(v as GostTLSVersion)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="VersionTLS12">TLS 1.2+</SelectItem>
                <SelectItem value="VersionTLS13">TLS 1.3 only</SelectItem>
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="tls-sni">{t("gost.tls.sni")}</Label>
            <Input
              id="tls-sni"
              value={sni}
              onChange={(e) => setSni(e.target.value)}
              placeholder="home.example.com"
            />
          </div>
        </div>

        {tlsMode === "external" && (
          <div className="space-y-3 rounded-lg border p-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="tls-cert-file">{t("gost.tls.certFile")}</Label>
                <Input
                  id="tls-cert-file"
                  value={certFile}
                  onChange={(e) => setCertFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/home/fullchain.pem"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="tls-key-file">{t("gost.tls.keyFile")}</Label>
                <Input
                  id="tls-key-file"
                  value={keyFile}
                  onChange={(e) => setKeyFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/home/privkey.pem"
                />
              </div>
            </div>
            <p className="text-xs text-muted-foreground">
              {t("gost.tls.externalHint")}
            </p>
          </div>
        )}

        <div className="flex justify-end">
          <Button
            type="button"
            onClick={() => saveTLS.mutate()}
            disabled={saveTLS.isPending}
          >
            {saveTLS.isPending
              ? t("common.actions.saving")
              : t("common.actions.save")}
          </Button>
        </div>

        <Separator />

        {tlsMode === "self-signed" && (
          <div className="space-y-3">
            <div className="grid gap-3 sm:grid-cols-3">
              <div className="space-y-1.5 sm:col-span-2">
                <Label htmlFor="self-cn">{t("gost.tls.selfSignedCN")}</Label>
                <Input
                  id="self-cn"
                  value={selfCN}
                  onChange={(e) => setSelfCN(e.target.value)}
                  placeholder="home.example.com"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="self-days">
                  {t("gost.tls.selfSignedDays")}
                </Label>
                <Input
                  id="self-days"
                  type="number"
                  min={1}
                  max={36500}
                  value={selfDays}
                  onChange={(e) => setSelfDays(e.target.value)}
                />
              </div>
            </div>
            <Button
              type="button"
              variant="outline"
              onClick={() => genCert.mutate()}
              disabled={genCert.isPending}
            >
              <ShieldIcon data-icon="inline-start" />
              {t("gost.actions.generateCert")}
            </Button>
          </div>
        )}

        {tlsMode === "imported" && (
          <div className="space-y-3">
            <div className="space-y-1.5">
              <Label htmlFor="pem-cert">{t("gost.tls.certPem")}</Label>
              <Textarea
                id="pem-cert"
                rows={4}
                className="font-mono text-xs"
                value={certPem}
                onChange={(e) => setCertPem(e.target.value)}
                placeholder="-----BEGIN CERTIFICATE-----"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="pem-key">{t("gost.tls.keyPem")}</Label>
              <Textarea
                id="pem-key"
                rows={4}
                className="font-mono text-xs"
                value={keyPem}
                onChange={(e) => setKeyPem(e.target.value)}
                placeholder="-----BEGIN PRIVATE KEY-----"
              />
            </div>
            <Button
              type="button"
              variant="outline"
              onClick={() => importCert.mutate()}
              disabled={
                importCert.isPending || !certPem.trim() || !keyPem.trim()
              }
            >
              <UploadIcon data-icon="inline-start" />
              {t("gost.actions.importCert")}
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  )
}
