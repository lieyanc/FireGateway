import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"

import { QueryError } from "@/components/common/query-state"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardHeader,
  CardTitle,
  CardDescription,
  CardContent,
  CardFooter,
} from "@/components/ui/card"
import {
  Field,
  FieldGroup,
  FieldLabel,
  FieldDescription,
  FieldError,
  FieldSet,
  FieldLegend,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { setRestartRequired } from "@/features/settings/restart"
import { useI18n } from "@/i18n"
import { api, isApiError } from "@/lib/api"
import { toastError } from "@/lib/errors"
import type {
  ClusterConnection,
  ClusterConnectionInfo,
  ClusterMode,
} from "@/lib/types"

const MODES: ClusterMode[] = ["failover", "active"]

const queryKey = ["cluster-connection"]
const defaults: ClusterConnection = {
  id: "",
  peerId: "",
  peerPort: 9091,
  peerToken: "",
  mode: "failover",
  primary: "",
  address: "",
  peerAddress: "",
  routerUrl: "",
  username: "",
  password: "",
  caFile: "",
  redirects: [],
  pollInterval: 2,
  failoverAfter: 10,
}

export function ClusterConnectionSettings() {
  const connection = useQuery({
    queryKey,
    queryFn: api.cluster.connection,
    refetchOnWindowFocus: false,
  })
  React.useEffect(() => {
    if (connection.data?.restartRequired) setRestartRequired(true)
  }, [connection.data?.restartRequired])
  if (connection.isError)
    return (
      <QueryError
        error={connection.error}
        onRetry={() => void connection.refetch()}
      />
    )
  if (!connection.data) return <Skeleton className="h-48" />
  return (
    <ConnectionForm
      key={JSON.stringify(connection.data)}
      info={connection.data}
    />
  )
}

function ConnectionForm({ info }: { info: ClusterConnectionInfo }) {
  const { t } = useI18n()
  const queryClient = useQueryClient()
  const [enabled, setEnabled] = React.useState(info.cluster !== null)
  const [nodeId, setNodeId] = React.useState(info.nodeId)
  const [draft, setDraft] = React.useState({ ...defaults, ...info.cluster })
  const [redirects, setRedirects] = React.useState(draft.redirects.join(", "))
  const [errorField, setErrorField] = React.useState("")
  const [fieldMessage, setFieldMessage] = React.useState("")
  const payload = {
    nodeId: nodeId.trim(),
    cluster: enabled
      ? {
          ...draft,
          redirects: redirects.split(/[\s,]+/).filter(Boolean),
        }
      : null,
  }
  const dirty =
    JSON.stringify(payload) !==
    JSON.stringify({
      nodeId: info.nodeId,
      cluster: info.cluster ? { ...defaults, ...info.cluster } : null,
    })
  const save = useMutation({
    mutationFn: api.cluster.saveConnection,
    onSuccess: (saved) => {
      // Do not keep newly entered credentials in the form after saving.
      setDraft((current) => ({ ...current, peerToken: "", password: "" }))
      queryClient.setQueryData(queryKey, saved)
      if (saved.restartRequired) setRestartRequired(true)
      toast.success(
        t(saved.restartRequired ? "settings.savedRestart" : "connection.saved")
      )
    },
    onError: (error) => {
      if (isApiError(error)) {
        setErrorField(error.field ?? "")
        setFieldMessage(error.message)
      }
      toastError(error, t)
    },
  })
  const test = useMutation({
    mutationFn: api.cluster.testPeer,
    onSuccess: () => toast.success(t("connection.testSuccess")),
    onError: (error) => toastError(error, t),
  })
  const busy = save.isPending || test.isPending
  const failover = draft.mode !== "active"
  type TextKey = Exclude<
    keyof ClusterConnection,
    "redirects" | "peerPort" | "pollInterval" | "failoverAfter" | "mode"
  >
  const textField = (
    key: TextKey,
    options: {
      placeholder?: string
      secret?: boolean
      configured?: boolean
      optional?: boolean
      locked?: boolean
      hint?: string
    } = {}
  ) => {
    const id = `connection-${key}`
    const invalid = errorField === `cluster.${key}`
    const disabled = busy || (options.locked && info.identityLocked)
    return (
      <Field data-invalid={invalid} data-disabled={disabled}>
        <FieldLabel htmlFor={id}>{t(`connection.${key}`)}</FieldLabel>
        <Input
          id={id}
          value={draft[key] ?? ""}
          type={options.secret ? "password" : "text"}
          autoComplete={options.secret ? "new-password" : "off"}
          spellCheck={false}
          disabled={disabled}
          aria-invalid={invalid}
          required={!options.optional && !options.configured}
          minLength={key === "peerToken" ? 32 : undefined}
          placeholder={
            options.configured
              ? t("connection.keepSecret")
              : options.placeholder
          }
          onChange={(event) => {
            const value = event.target.value
            setDraft((current) => ({
              ...current,
              [key]: options.secret ? value : value.trim(),
            }))
            setErrorField("")
          }}
        />
        {options.hint && <FieldDescription>{options.hint}</FieldDescription>}
        {invalid && <FieldError>{fieldMessage}</FieldError>}
      </Field>
    )
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("connection.title")}</CardTitle>
        <CardDescription>{t("connection.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <form
          id="cluster-connection-form"
          onSubmit={(event) => {
            event.preventDefault()
            setErrorField("")
            save.mutate(payload)
          }}
        >
          <FieldGroup>
            {info.restartRequired && (
              <Alert>
                <AlertDescription>{t("connection.pending")}</AlertDescription>
              </Alert>
            )}
            <Field
              orientation="horizontal"
              data-disabled={busy || info.identityLocked}
            >
              <Switch
                id="connection-enabled"
                checked={enabled}
                disabled={busy || info.identityLocked}
                onCheckedChange={setEnabled}
              />
              <FieldLabel htmlFor="connection-enabled">
                {t("connection.enabled")}
              </FieldLabel>
            </Field>
            {enabled && (
              <>
                <FieldSet>
                  <FieldLegend>{t("connection.identity")}</FieldLegend>
                  <FieldDescription>
                    {t(
                      info.identityLocked
                        ? "connection.locked"
                        : "connection.identityHint"
                    )}
                  </FieldDescription>
                  <FieldGroup className="grid gap-4 sm:grid-cols-2">
                    <Field
                      data-disabled={busy || info.identityLocked}
                      data-invalid={errorField === "node.id"}
                    >
                      <FieldLabel htmlFor="connection-nodeId">
                        {t("connection.nodeId")}
                      </FieldLabel>
                      <Input
                        id="connection-nodeId"
                        value={nodeId}
                        required
                        placeholder="gateway-a"
                        disabled={busy || info.identityLocked}
                        aria-invalid={errorField === "node.id"}
                        onChange={(event) => {
                          setNodeId(event.target.value.trim())
                          setErrorField("")
                        }}
                      />
                      {errorField === "node.id" && (
                        <FieldError>{fieldMessage}</FieldError>
                      )}
                    </Field>
                    {textField("id", { placeholder: "dmz", locked: true })}
                    {textField("peerId", {
                      placeholder: "gateway-b",
                      locked: true,
                    })}
                  </FieldGroup>
                </FieldSet>
                <FieldSet>
                  <FieldLegend>{t("connection.traffic")}</FieldLegend>
                  <FieldDescription>
                    {t("connection.trafficHint")}
                  </FieldDescription>
                  <FieldGroup className="grid gap-4 sm:grid-cols-2">
                    <Field
                      data-disabled={busy}
                      data-invalid={errorField === "cluster.mode"}
                    >
                      <FieldLabel htmlFor="connection-mode">
                        {t("connection.mode")}
                      </FieldLabel>
                      <Select
                        items={Object.fromEntries(
                          MODES.map((mode) => [mode, t(`connection.mode_${mode}`)])
                        )}
                        value={draft.mode}
                        disabled={busy}
                        onValueChange={(value) => {
                          if (!value) return
                          setDraft((current) => ({
                            ...current,
                            mode: value as ClusterMode,
                          }))
                          setErrorField("")
                        }}
                      >
                        <SelectTrigger
                          id="connection-mode"
                          className="w-full"
                          aria-invalid={errorField === "cluster.mode"}
                        >
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {MODES.map((mode) => (
                            <SelectItem key={mode} value={mode}>
                              {t(`connection.mode_${mode}`)}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        {t(
                          `connection.modeHint_${failover ? "failover" : "active"}`
                        )}
                      </FieldDescription>
                      {errorField === "cluster.mode" && (
                        <FieldError>{fieldMessage}</FieldError>
                      )}
                    </Field>
                    {failover &&
                      textField("primary", {
                        placeholder: nodeId || "gateway-a",
                        hint: t("connection.primaryHint"),
                      })}
                  </FieldGroup>
                </FieldSet>
                <FieldSet>
                  <FieldLegend>{t("connection.peer")}</FieldLegend>
                  <FieldDescription>
                    {t("connection.peerHint")}
                  </FieldDescription>
                  <FieldGroup className="grid gap-4 sm:grid-cols-2">
                    {textField("address", { placeholder: "192.168.1.10" })}
                    {textField("peerAddress", { placeholder: "192.168.1.11" })}
                    <Field
                      data-disabled={busy}
                      data-invalid={errorField === "cluster.peerPort"}
                    >
                      <FieldLabel htmlFor="connection-peerPort">
                        {t("connection.peerPort")}
                      </FieldLabel>
                      <Input
                        id="connection-peerPort"
                        type="number"
                        required
                        step={1}
                        min={1}
                        max={65535}
                        placeholder="9091"
                        value={draft.peerPort}
                        disabled={busy}
                        aria-invalid={errorField === "cluster.peerPort"}
                        onChange={(event) => {
                          setDraft((current) => ({
                            ...current,
                            peerPort: Number(event.target.value),
                          }))
                          setErrorField("")
                        }}
                      />
                      <FieldDescription>
                        {t("connection.peerPortHint")}
                      </FieldDescription>
                      {errorField === "cluster.peerPort" && (
                        <FieldError>{fieldMessage}</FieldError>
                      )}
                    </Field>
                    {textField("peerToken", {
                      secret: true,
                      configured: info.peerTokenConfigured,
                      hint: t("connection.tokenHint"),
                    })}
                    <Field
                      data-disabled={busy}
                      data-invalid={errorField === "cluster.pollInterval"}
                    >
                      <FieldLabel htmlFor="connection-pollInterval">
                        {t("connection.pollInterval")}
                      </FieldLabel>
                      <Input
                        id="connection-pollInterval"
                        type="number"
                        required
                        step={1}
                        min={1}
                        max={5}
                        value={draft.pollInterval}
                        disabled={busy}
                        aria-invalid={errorField === "cluster.pollInterval"}
                        onChange={(event) => {
                          setDraft((current) => ({
                            ...current,
                            pollInterval: Number(event.target.value),
                          }))
                          setErrorField("")
                        }}
                      />
                      {errorField === "cluster.pollInterval" && (
                        <FieldError>{fieldMessage}</FieldError>
                      )}
                    </Field>
                  </FieldGroup>
                </FieldSet>
                {failover && (
                  <FieldSet>
                    <FieldLegend>{t("connection.upstream")}</FieldLegend>
                    <FieldDescription>
                      {t("connection.upstreamHint")}
                    </FieldDescription>
                    <FieldGroup className="grid gap-4 sm:grid-cols-2">
                      {textField("routerUrl", {
                        placeholder: "https://192.168.1.1/ubus",
                      })}
                      {textField("username")}
                      {textField("password", {
                        secret: true,
                        configured: info.routerPasswordConfigured,
                      })}
                      {textField("caFile", {
                        optional: true,
                        hint: t("connection.caHint"),
                      })}
                      <Field
                        data-disabled={busy}
                        data-invalid={errorField === "cluster.redirects"}
                      >
                        <FieldLabel htmlFor="connection-redirects">
                          {t("connection.redirects")}
                        </FieldLabel>
                        <Input
                          id="connection-redirects"
                          value={redirects}
                          required
                          disabled={busy}
                          aria-invalid={errorField === "cluster.redirects"}
                          placeholder="dmz"
                          onChange={(event) => {
                            setRedirects(event.target.value)
                            setErrorField("")
                          }}
                        />
                        <FieldDescription>
                          {t("connection.redirectsHint")}
                        </FieldDescription>
                        {errorField === "cluster.redirects" && (
                          <FieldError>{fieldMessage}</FieldError>
                        )}
                      </Field>
                      <Field
                        data-disabled={busy}
                        data-invalid={errorField === "cluster.failoverAfter"}
                      >
                        <FieldLabel htmlFor="connection-failoverAfter">
                          {t("connection.failoverAfter")}
                        </FieldLabel>
                        <Input
                          id="connection-failoverAfter"
                          type="number"
                          required
                          step={1}
                          min={Math.max(10, 3 * draft.pollInterval)}
                          max={300}
                          value={draft.failoverAfter}
                          disabled={busy}
                          aria-invalid={errorField === "cluster.failoverAfter"}
                          onChange={(event) => {
                            setDraft((current) => ({
                              ...current,
                              failoverAfter: Number(event.target.value),
                            }))
                            setErrorField("")
                          }}
                        />
                        {errorField === "cluster.failoverAfter" && (
                          <FieldError>{fieldMessage}</FieldError>
                        )}
                      </Field>
                    </FieldGroup>
                  </FieldSet>
                )}
              </>
            )}
          </FieldGroup>
        </form>
      </CardContent>
      <CardFooter className="flex flex-wrap gap-2">
        <Button
          form="cluster-connection-form"
          type="submit"
          disabled={busy || !dirty}
        >
          {save.isPending && <Spinner data-icon="inline-start" />}
          {t("connection.save")}
        </Button>
        <Button
          type="button"
          variant="outline"
          disabled={busy || dirty || !info.cluster}
          onClick={() => test.mutate()}
        >
          {test.isPending && <Spinner data-icon="inline-start" />}
          {t("connection.test")}
        </Button>
        <p className="w-full text-sm text-muted-foreground">
          {t("connection.testHint")}
        </p>
      </CardFooter>
    </Card>
  )
}
