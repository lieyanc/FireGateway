import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { ShieldCheckIcon, SparklesIcon } from "lucide-react"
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
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { useI18n } from "@/i18n"
import { api } from "@/lib/api"
import { toastError } from "@/lib/errors"
import { qk, useGostConfig } from "@/lib/queries"
import type { GostACLConfig, GostNetworkHints } from "@/lib/types"

function splitLines(text: string): string[] {
  return text
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function AclTab() {
  const queryClient = useQueryClient()
  const configQ = useGostConfig()

  if (configQ.isError) {
    return (
      <QueryError
        error={configQ.error}
        onRetry={() => void configQ.refetch()}
      />
    )
  }
  if (configQ.isPending) return <Skeleton className="h-72 w-full" />

  return (
    <AclEditor
      key={configQ.dataUpdatedAt}
      acl={configQ.data.config.acl}
      detected={configQ.data.detected}
      onSaved={() => {
        void queryClient.invalidateQueries({ queryKey: qk.gostConfig })
        void queryClient.invalidateQueries({ queryKey: qk.gostStatus })
      }}
    />
  )
}

function AclEditor({
  acl,
  detected,
  onSaved,
}: {
  acl: GostACLConfig
  detected: GostNetworkHints
  onSaved: () => void
}) {
  const { t } = useI18n()
  const [cidrsText, setCidrsText] = React.useState(() => acl.cidrs.join("\n"))
  const [domainsText, setDomainsText] = React.useState(() =>
    acl.domains.join("\n")
  )
  const [blockLoopback, setBlockLoopback] = React.useState(acl.blockLoopback)
  const [bypassResolved, setBypassResolved] = React.useState(acl.bypassResolved)

  const save = useMutation({
    mutationFn: () =>
      api.gost.saveConfig({
        acl: {
          cidrs: splitLines(cidrsText),
          domains: splitLines(domainsText),
          blockLoopback,
          bypassResolved,
        },
      }),
    onSuccess: () => {
      toast.success(t("gost.acl.saved"))
      onSaved()
    },
    onError: (err) => toastError(err, t),
  })

  const fillDetected = () => {
    if (detected.cidrs.length > 0) {
      const merged = Array.from(
        new Set([...splitLines(cidrsText), ...detected.cidrs])
      )
      setCidrsText(merged.join("\n"))
    }
    if (detected.domains.length > 0) {
      const mergedDoms = Array.from(
        new Set([...splitLines(domainsText), ...detected.domains])
      )
      setDomainsText(mergedDoms.join("\n"))
    }
  }

  return (
    <div className="space-y-4">
      <Alert>
        <ShieldCheckIcon />
        <AlertTitle>{t("gost.acl.bannerTitle")}</AlertTitle>
        <AlertDescription>{t("gost.acl.bannerDesc")}</AlertDescription>
      </Alert>

      <Card>
        <CardHeader>
          <CardTitle>{t("gost.acl.detectedTitle")}</CardTitle>
          <CardAction>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={fillDetected}
              disabled={
                detected.cidrs.length === 0 && detected.domains.length === 0
              }
            >
              <SparklesIcon data-icon="inline-start" />
              {t("gost.actions.useDetected")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="grid gap-3 sm:grid-cols-3">
          <div>
            <div className="mb-1 text-xs text-muted-foreground">
              {t("gost.acl.detectedCidrs")}
            </div>
            <div className="flex flex-wrap gap-1.5">
              {detected.cidrs.length > 0 ? (
                detected.cidrs.map((c) => (
                  <Badge key={c} variant="secondary" className="font-mono">
                    {c}
                  </Badge>
                ))
              ) : (
                <span className="text-xs text-muted-foreground">—</span>
              )}
            </div>
          </div>

          <div>
            <div className="mb-1 text-xs text-muted-foreground">
              {t("gost.acl.detectedDns")}
            </div>
            <div className="flex flex-wrap gap-1.5">
              {detected.dnsServers.length > 0 ? (
                detected.dnsServers.map((d) => (
                  <Badge key={d} variant="secondary" className="font-mono">
                    {d}
                  </Badge>
                ))
              ) : (
                <span className="text-xs text-muted-foreground">—</span>
              )}
            </div>
          </div>

          <div>
            <div className="mb-1 text-xs text-muted-foreground">
              {t("gost.acl.detectedDomains")}
            </div>
            <div className="flex flex-wrap gap-1.5">
              {detected.domains.length > 0 ? (
                detected.domains.map((d) => (
                  <Badge key={d} variant="secondary" className="font-mono">
                    {d}
                  </Badge>
                ))
              ) : (
                <span className="text-xs text-muted-foreground">—</span>
              )}
            </div>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{t("gost.acl.title")}</CardTitle>
          <CardDescription>{t("gost.acl.description")}</CardDescription>
        </CardHeader>
        <CardContent>
          <form
            onSubmit={(e) => {
              e.preventDefault()
              save.mutate()
            }}
            className="space-y-4"
          >
            <div className="space-y-1.5">
              <Label htmlFor="acl-cidrs">{t("gost.acl.cidrsLabel")}</Label>
              <Textarea
                id="acl-cidrs"
                rows={4}
                className="font-mono text-xs"
                value={cidrsText}
                onChange={(e) => setCidrsText(e.target.value)}
                placeholder={"192.168.1.0/24\n10.0.0.0/16"}
              />
              <p className="text-xs text-muted-foreground">
                {t("gost.acl.cidrsHint")}
              </p>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="acl-domains">{t("gost.acl.domainsLabel")}</Label>
              <Textarea
                id="acl-domains"
                rows={3}
                className="font-mono text-xs"
                value={domainsText}
                onChange={(e) => setDomainsText(e.target.value)}
                placeholder={"home.arpa\nlan"}
              />
              <p className="text-xs text-muted-foreground">
                {t("gost.acl.domainsHint")}
              </p>
            </div>

            <div className="flex items-start justify-between gap-4 rounded-lg border p-3">
              <div className="space-y-0.5">
                <Label htmlFor="acl-loopback">
                  {t("gost.acl.blockLoopback")}
                </Label>
                <p className="text-xs text-muted-foreground">
                  {t("gost.acl.blockLoopbackHint")}
                </p>
              </div>
              <Switch
                id="acl-loopback"
                checked={blockLoopback}
                onCheckedChange={setBlockLoopback}
              />
            </div>

            <div className="flex items-start justify-between gap-4 rounded-lg border p-3">
              <div className="space-y-0.5">
                <Label htmlFor="acl-resolved">
                  {t("gost.acl.bypassResolved")}
                </Label>
                <p className="text-xs text-muted-foreground">
                  {t("gost.acl.bypassResolvedHint")}
                </p>
              </div>
              <Switch
                id="acl-resolved"
                checked={bypassResolved}
                onCheckedChange={setBypassResolved}
              />
            </div>

            <div className="flex justify-end">
              <Button type="submit" disabled={save.isPending}>
                {save.isPending
                  ? t("common.actions.saving")
                  : t("common.actions.save")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  )
}
