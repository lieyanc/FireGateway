import * as React from "react"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { AlertTriangleIcon } from "lucide-react"

import { CopyButton } from "@/components/common/copy-button"
import { QueryError } from "@/components/common/query-state"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { useI18n } from "@/i18n"
import { api } from "@/lib/api"
import type { GostCredential } from "@/lib/types"

function useDebouncedValue<T>(value: T, delayMs: number): T {
  const [debounced, setDebounced] = React.useState(value)
  React.useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(value), delayMs)
    return () => window.clearTimeout(timer)
  }, [value, delayMs])
  return debounced
}

const WARNING_KEY_MAP = {
  public_host_missing: "gost.credentials.warnings.public_host_missing",
  cert_unavailable: "gost.credentials.warnings.cert_unavailable",
  cert_expired: "gost.credentials.warnings.cert_expired",
  credential_disabled: "gost.credentials.warnings.credential_disabled",
} as const

export function ExportFireXDialog({
  credential,
  onClose,
}: {
  credential: GostCredential | null
  onClose: () => void
}) {
  const { t } = useI18n()
  const [serverOverride, setServerOverride] = React.useState("")
  const [sniOverride, setSniOverride] = React.useState("")
  const [skipCertVerify, setSkipCertVerify] = React.useState(false)
  const [pinFingerprint, setPinFingerprint] = React.useState<
    boolean | undefined
  >(undefined)

  const debouncedServer = useDebouncedValue(serverOverride.trim(), 300)
  const debouncedSni = useDebouncedValue(sniOverride.trim(), 300)

  const exportQ = useQuery({
    queryKey: [
      "gost",
      "export",
      credential?.id ?? "",
      debouncedServer,
      debouncedSni,
      skipCertVerify,
      pinFingerprint,
    ] as const,
    queryFn: () =>
      api.gost.exportCredential(credential!.id, {
        server: debouncedServer || undefined,
        sni: debouncedSni || undefined,
        skipCertVerify,
        ...(skipCertVerify
          ? { pinFingerprint: false }
          : pinFingerprint !== undefined
            ? { pinFingerprint }
            : {}),
      }),
    enabled: credential !== null,
    placeholderData: keepPreviousData,
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
  })

  const data = exportQ.data
  const effectivePin =
    !skipCertVerify && (pinFingerprint ?? data?.certSelfSigned ?? false)
  const warningMessages = React.useMemo(() => {
    if (!data) return []
    if (data.warningCodes && data.warningCodes.length > 0) {
      return data.warningCodes.map((code, idx) => {
        const key = WARNING_KEY_MAP[code as keyof typeof WARNING_KEY_MAP]
        return key ? t(key) : (data.warnings?.[idx] ?? code)
      })
    }
    return data.warnings ?? []
  }, [data, t])

  return (
    <Dialog
      open={credential !== null}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {t("gost.credentials.exportTitle")}
            {credential ? ` — ${credential.username}` : ""}
          </DialogTitle>
          <DialogDescription>
            {t("gost.credentials.exportDesc")}
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <Label htmlFor="exp-server" className="text-xs">
                {t("gost.credentials.serverOverride")}
              </Label>
              <Input
                id="exp-server"
                value={serverOverride}
                onChange={(e) => setServerOverride(e.target.value)}
                placeholder="home.example.com"
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="exp-sni" className="text-xs">
                {t("gost.credentials.sniOverride")}
              </Label>
              <Input
                id="exp-sni"
                value={sniOverride}
                onChange={(e) => setSniOverride(e.target.value)}
                placeholder="home.example.com"
              />
            </div>
          </div>

          <div className="flex flex-col gap-2 rounded-lg border p-3">
            <div className="flex items-center justify-between gap-2">
              <Label htmlFor="exp-pin" className="text-xs font-normal">
                {t("gost.credentials.pinFingerprint")}
              </Label>
              <Switch
                id="exp-pin"
                checked={effectivePin}
                disabled={skipCertVerify}
                onCheckedChange={setPinFingerprint}
              />
            </div>
            <div className="flex items-center justify-between gap-2">
              <Label htmlFor="exp-skip" className="text-xs font-normal">
                {t("gost.credentials.skipCertVerify")}
              </Label>
              <Switch
                id="exp-skip"
                checked={skipCertVerify}
                onCheckedChange={setSkipCertVerify}
              />
            </div>
          </div>

          {exportQ.isError ? (
            <QueryError
              error={exportQ.error}
              onRetry={() => void exportQ.refetch()}
            />
          ) : !data ? (
            <Skeleton className="h-44 w-full" />
          ) : (
            <>
              {warningMessages.length > 0 && (
                <Alert>
                  <AlertTriangleIcon />
                  <AlertDescription>
                    <ul className="list-disc pl-4 text-xs">
                      {warningMessages.map((w, i) => (
                        <li key={i}>{w}</li>
                      ))}
                    </ul>
                  </AlertDescription>
                </Alert>
              )}

              <Tabs defaultValue="relay" className="gap-3">
                <TabsList>
                  <TabsTrigger value="relay">
                    {t("gost.credentials.relayYamlTab")}
                  </TabsTrigger>
                  {data.httpForm && (
                    <TabsTrigger value="http">
                      {t("gost.credentials.httpFormTab")}
                    </TabsTrigger>
                  )}
                  <TabsTrigger value="routing">
                    {t("gost.credentials.routingTab")}
                  </TabsTrigger>
                </TabsList>

                <TabsContent value="relay" className="space-y-2">
                  <div className="relative rounded-lg border bg-muted/40 p-3">
                    <div className="absolute top-2 right-2">
                      <CopyButton value={data.relayYaml} size="sm" />
                    </div>
                    <pre className="overflow-x-auto pr-20 font-mono text-xs leading-relaxed">
                      {data.relayYaml}
                    </pre>
                  </div>
                </TabsContent>

                {data.httpForm && (
                  <TabsContent value="http" className="space-y-3">
                    <div className="grid gap-2 sm:grid-cols-2">
                      {(
                        [
                          ["Server", data.httpForm.server],
                          ["Port", String(data.httpForm.port)],
                          ["Username", data.httpForm.username],
                          ["Password", data.httpForm.password],
                          ["TLS", "true"],
                          ...(data.httpForm.sni
                            ? [["SNI", data.httpForm.sni]]
                            : []),
                          ...(data.httpForm.fingerprint
                            ? [["Fingerprint", data.httpForm.fingerprint]]
                            : []),
                        ] as [string, string][]
                      ).map(([k, v]) => (
                        <div
                          key={k}
                          className="flex items-center justify-between gap-2 rounded-md border p-2"
                        >
                          <div className="min-w-0">
                            <div className="text-[11px] text-muted-foreground">
                              {k}
                            </div>
                            <div className="truncate font-mono text-xs">
                              {v}
                            </div>
                          </div>
                          <CopyButton value={v} size="icon-sm" />
                        </div>
                      ))}
                    </div>
                    {data.httpYaml && (
                      <div className="relative rounded-lg border bg-muted/40 p-3">
                        <div className="absolute top-2 right-2">
                          <CopyButton value={data.httpYaml} size="sm" />
                        </div>
                        <pre className="overflow-x-auto pr-20 font-mono text-xs leading-relaxed">
                          {data.httpYaml}
                        </pre>
                      </div>
                    )}
                  </TabsContent>
                )}

                <TabsContent value="routing" className="space-y-3">
                  <div className="grid gap-3 sm:grid-cols-3">
                    <div className="rounded-lg border p-2.5">
                      <div className="mb-1 flex items-center justify-between">
                        <span className="text-xs font-medium">
                          {t("gost.credentials.routingCidrs")}
                        </span>
                        <CopyButton
                          value={data.routing.cidrs.join("\n")}
                          size="icon-sm"
                        />
                      </div>
                      <div className="whitespace-pre-line font-mono text-xs text-muted-foreground">
                        {data.routing.cidrs.length > 0
                          ? data.routing.cidrs.join("\n")
                          : "—"}
                      </div>
                    </div>

                    <div className="rounded-lg border p-2.5">
                      <div className="mb-1 flex items-center justify-between">
                        <span className="text-xs font-medium">
                          {t("gost.credentials.routingDns")}
                        </span>
                        {data.routing.dnsServers.length > 0 && (
                          <CopyButton
                            value={data.routing.dnsServers.join("\n")}
                            size="icon-sm"
                          />
                        )}
                      </div>
                      <div className="whitespace-pre-line font-mono text-xs text-muted-foreground">
                        {data.routing.dnsServers.length > 0
                          ? data.routing.dnsServers.join("\n")
                          : "—"}
                      </div>
                    </div>

                    <div className="rounded-lg border p-2.5">
                      <div className="mb-1 flex items-center justify-between">
                        <span className="text-xs font-medium">
                          {t("gost.credentials.routingDomains")}
                        </span>
                        {data.routing.domains.length > 0 && (
                          <CopyButton
                            value={data.routing.domains.join("\n")}
                            size="icon-sm"
                          />
                        )}
                      </div>
                      <div className="whitespace-pre-line font-mono text-xs text-muted-foreground">
                        {data.routing.domains.length > 0
                          ? data.routing.domains.join("\n")
                          : "—"}
                      </div>
                    </div>
                  </div>

                  {data.routing.rulesText && (
                    <div className="space-y-1.5">
                      <Label className="text-xs">
                        {t("gost.credentials.routingRules")}
                      </Label>
                      <div className="relative rounded-lg border bg-muted/40 p-3">
                        <div className="absolute top-2 right-2">
                          <CopyButton
                            value={data.routing.rulesText}
                            size="sm"
                          />
                        </div>
                        <pre className="overflow-x-auto pr-20 font-mono text-xs leading-relaxed">
                          {data.routing.rulesText}
                        </pre>
                      </div>
                    </div>
                  )}
                </TabsContent>
              </Tabs>
            </>
          )}
        </div>

        <DialogFooter>
          <Button onClick={onClose}>{t("common.actions.close")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
