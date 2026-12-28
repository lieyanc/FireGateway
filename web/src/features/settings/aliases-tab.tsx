import * as React from "react"
import { useForm } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { BookTextIcon, PencilIcon, PlusIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"
import { z } from "zod"

import { ConfirmDialog } from "@/components/common/confirm-dialog"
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
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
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
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"
import { useI18n, type Translate } from "@/i18n"
import { api, isApiError } from "@/lib/api"
import { errorMessage, toastError } from "@/lib/errors"
import { qk, useAliases } from "@/lib/queries"
import type { AliasList, AliasNode, AliasView } from "@/lib/types"
import { isIPv4, isIPv6, isValidHost } from "@/features/rules/schema"

export function AliasesTab() {
  const { t } = useI18n()
  const queryClient = useQueryClient()
  const aliases = useAliases()
  // alias null creates one. The target outlives closing, so the dialog keeps
  // its content during the close animation; key remounts the form per open.
  const [dialog, setDialog] = React.useState({
    open: false,
    alias: null as AliasView | null,
    key: 0,
  })
  const openDialog = (alias: AliasView | null) =>
    setDialog((d) => ({ open: true, alias, key: d.key + 1 }))
  const [deleting, setDeleting] = React.useState<AliasView | null>(null)

  const remove = useMutation({
    mutationFn: (alias: AliasView) => api.aliases.remove(alias.name),
    onSuccess: () => toast.success(t("aliases.deleted")),
    onError: (error) => toastError(error, t),
    onSettled: () => invalidateResolution(queryClient),
  })

  const data = aliases.data
  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle>{t("aliases.title")}</CardTitle>
          <CardDescription>{t("aliases.description")}</CardDescription>
          <CardAction>
            <Button size="sm" disabled={!data} onClick={() => openDialog(null)}>
              <PlusIcon data-icon="inline-start" />
              {t("aliases.create")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {aliases.isPending ? (
            <div className="flex flex-col gap-2">
              {Array.from({ length: 3 }, (_, i) => (
                <Skeleton key={i} className="h-9" />
              ))}
            </div>
          ) : aliases.isError ? (
            <QueryError
              error={aliases.error}
              onRetry={() => void aliases.refetch()}
            />
          ) : data!.items.length === 0 ? (
            <Empty className="border py-10">
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <BookTextIcon />
                </EmptyMedia>
                <EmptyTitle>{t("aliases.empty")}</EmptyTitle>
                <EmptyDescription>{t("aliases.emptyHint")}</EmptyDescription>
              </EmptyHeader>
              <EmptyContent>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => openDialog(null)}
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("aliases.create")}
                </Button>
              </EmptyContent>
            </Empty>
          ) : (
            <AliasTable
              list={data!}
              onEdit={openDialog}
              onDelete={setDeleting}
            />
          )}
        </CardContent>
      </Card>

      {data && <BuiltinCard list={data} />}

      {data && (
        <AliasDialog
          key={dialog.key}
          open={dialog.open}
          alias={dialog.alias}
          list={data}
          onOpenChange={(open) => setDialog((d) => ({ ...d, open }))}
        />
      )}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => !open && setDeleting(null)}
        title={t("aliases.deleteTitle", { name: deleting?.name ?? "" })}
        description={t("aliases.deleteDescription")}
        confirmLabel={t("aliases.delete")}
        onConfirm={() => deleting && remove.mutateAsync(deleting)}
      />
    </div>
  )
}

/** Alias changes re-resolve rules on every node. */
function invalidateResolution(queryClient: ReturnType<typeof useQueryClient>) {
  for (const queryKey of [qk.aliases, qk.rules, qk.node, qk.cluster]) {
    void queryClient.invalidateQueries({ queryKey })
  }
}

/** What a name stands for on each node; errors are highlighted. */
function Resolution({
  alias,
  nodes,
}: {
  alias: AliasView
  nodes: AliasNode[]
}) {
  const { t } = useI18n()
  const single = nodes.length <= 1
  return (
    <div className="flex flex-col gap-0.5 font-mono text-xs">
      {nodes.map((node) => {
        const error = alias.errors?.[node.id]
        const value = alias.resolved?.[node.id]
        if (!error && !value) return null
        const text = single
          ? (error ?? value)
          : t("aliases.perNode", {
              node: node.id,
              address: error ?? value ?? "",
            })
        return (
          <span
            key={node.id}
            className={error ? "break-all text-destructive" : "break-all"}
          >
            {text}
          </span>
        )
      })}
    </div>
  )
}

function AliasTable({
  list,
  onEdit,
  onDelete,
}: {
  list: AliasList
  onEdit: (alias: AliasView) => void
  onDelete: (alias: AliasView) => void
}) {
  const { t } = useI18n()
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>{t("aliases.columns.name")}</TableHead>
          <TableHead>{t("aliases.columns.address")}</TableHead>
          <TableHead>{t("aliases.columns.resolved")}</TableHead>
          <TableHead>{t("aliases.columns.usedBy")}</TableHead>
          <TableHead className="w-20">
            <span className="sr-only">{t("aliases.columns.actions")}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {list.items.map((alias) => (
          <TableRow key={alias.name}>
            <TableCell className="max-w-48 align-top">
              <div className="truncate font-mono text-xs font-medium">
                {alias.name}
              </div>
              {alias.remark && (
                <div className="truncate text-xs text-muted-foreground">
                  {alias.remark}
                </div>
              )}
            </TableCell>
            <TableCell className="align-top">
              <div className="flex flex-col gap-0.5 font-mono text-xs">
                <span className="break-all">
                  {alias.address || (
                    <span className="text-muted-foreground">
                      {t("aliases.unused")}
                    </span>
                  )}
                </span>
                {Object.entries(alias.nodes ?? {}).map(([node, address]) => (
                  <span key={node} className="break-all text-muted-foreground">
                    {t("aliases.perNode", { node, address })}
                  </span>
                ))}
              </div>
            </TableCell>
            <TableCell className="align-top">
              <Resolution alias={alias} nodes={list.nodes} />
            </TableCell>
            <TableCell className="max-w-40 align-top text-xs">
              {alias.usedBy ? (
                <span className="break-all">{alias.usedBy}</span>
              ) : (
                <span className="text-muted-foreground">
                  {t("aliases.unused")}
                </span>
              )}
            </TableCell>
            <TableCell className="text-right align-top whitespace-nowrap">
              <Tooltip>
                <TooltipTrigger
                  render={
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("aliases.edit")}
                      onClick={() => onEdit(alias)}
                    />
                  }
                >
                  <PencilIcon />
                </TooltipTrigger>
                <TooltipContent>{t("aliases.edit")}</TooltipContent>
              </Tooltip>
              <Tooltip>
                <TooltipTrigger render={<span className="inline-flex" />}>
                  {/* A disabled button fires no pointer events; the span keeps the tooltip. */}
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("aliases.delete")}
                    disabled={Boolean(alias.usedBy)}
                    onClick={() => onDelete(alias)}
                  >
                    <Trash2Icon />
                  </Button>
                </TooltipTrigger>
                <TooltipContent className="max-w-80 break-words">
                  {alias.usedBy
                    ? t("aliases.inUse", { name: alias.usedBy })
                    : t("aliases.delete")}
                </TooltipContent>
              </Tooltip>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function BuiltinCard({ list }: { list: AliasList }) {
  const { t } = useI18n()
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("aliases.builtinTitle")}</CardTitle>
        <CardDescription>{t("aliases.builtinHint")}</CardDescription>
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-[auto_1fr] items-baseline gap-x-6 gap-y-2 text-sm">
          {list.builtin.map((alias) => {
            const node = list.nodes.find((n) => n.id === alias.name)
            return (
              <React.Fragment key={alias.name}>
                <dt className="flex items-center gap-1.5">
                  <span className="font-mono text-xs font-medium">
                    {alias.name}
                  </span>
                  {node?.self && (
                    <Badge variant="secondary">{t("aliases.thisNode")}</Badge>
                  )}
                </dt>
                <dd>
                  {/* A node ID means the same address everywhere. */}
                  {node ? (
                    <span className="font-mono text-xs break-all">
                      {alias.address}
                    </span>
                  ) : (
                    <Resolution alias={alias} nodes={list.nodes} />
                  )}
                </dd>
              </React.Fragment>
            )
          })}
        </dl>
      </CardContent>
    </Card>
  )
}

type AliasFormValues = {
  name: string
  address: string
  /** One entry per cluster node, in the order of AliasList.nodes. */
  nodeAddresses: string[]
  remark: string
}

function makeAliasSchema(t: Translate, nodes: AliasNode[], editing: boolean) {
  const reserved = new Set(["self", "localhost", ...nodes.map((n) => n.id)])
  const host = (value: string) => !value.trim() || isValidHost(value)
  return z
    .object({
      name: z.string(),
      address: z.string(),
      nodeAddresses: z.array(z.string()),
      remark: z.string().max(256, t("aliases.errors.remarkTooLong")),
    })
    .superRefine((v, ctx) => {
      const issue = (path: (string | number)[], message: string) =>
        ctx.addIssue({ code: "custom", path, message })
      const name = v.name.trim()
      if (!editing) {
        if (!name) issue(["name"], t("aliases.errors.nameRequired"))
        else if (
          name.length > 253 ||
          !/^[a-z0-9_-]{1,63}(\.[a-z0-9_-]{1,63})*$/.test(name)
        )
          issue(["name"], t("aliases.errors.nameInvalid"))
        else if (isIPv4(name) || isIPv6(name))
          issue(["name"], t("aliases.errors.nameIp"))
        else if (
          [...reserved].some((r) => r.toLowerCase() === name.toLowerCase())
        )
          issue(["name"], t("aliases.errors.nameReserved", { name }))
      }
      if (!host(v.address))
        issue(["address"], t("aliases.errors.addressInvalid"))
      v.nodeAddresses.forEach((value, index) => {
        if (!host(value))
          issue(["nodeAddresses", index], t("aliases.errors.addressInvalid"))
      })
      if (!v.address.trim() && v.nodeAddresses.every((a) => !a.trim()))
        issue(["address"], t("aliases.errors.addressRequired"))
    })
}

function AliasDialog({
  open,
  alias,
  list,
  onOpenChange,
}: {
  open: boolean
  alias: AliasView | null
  list: AliasList
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useI18n()
  const queryClient = useQueryClient()
  // Per-node addresses only make sense with a peer; keep any existing ones.
  const perNode =
    list.nodes.length > 1 || Object.keys(alias?.nodes ?? {}).length > 0
  const editing = alias !== null
  const schema = React.useMemo(
    () => makeAliasSchema(t, list.nodes, editing),
    [t, list.nodes, editing]
  )
  const form = useForm<AliasFormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: alias?.name ?? "",
      address: alias?.address ?? "",
      nodeAddresses: list.nodes.map((n) => alias?.nodes?.[n.id] ?? ""),
      remark: alias?.remark ?? "",
    },
  })
  const { errors, isSubmitting } = form.formState

  const onSubmit = async (values: AliasFormValues) => {
    const name = alias?.name ?? values.name.trim()
    const nodes: Record<string, string> = {}
    list.nodes.forEach((node, index) => {
      const value = values.nodeAddresses[index]?.trim()
      if (value && node.id) nodes[node.id] = value
    })
    try {
      await api.aliases.save(name, {
        address: values.address.trim() || undefined,
        nodes: Object.keys(nodes).length ? nodes : undefined,
        remark: values.remark.trim() || undefined,
      })
      toast.success(t("aliases.saved"))
      invalidateResolution(queryClient)
      onOpenChange(false)
    } catch (error) {
      const field = isApiError(error) ? (error.field ?? "") : ""
      const message = errorMessage(error, t)
      if (field === "name" && !editing) form.setError("name", { message })
      else if (field === "address") form.setError("address", { message })
      else if (field === "remark") form.setError("remark", { message })
      else if (field.startsWith("nodes.")) {
        const index = list.nodes.findIndex(
          (n) => n.id === field.slice("nodes.".length)
        )
        if (index >= 0) form.setError(`nodeAddresses.${index}`, { message })
        else form.setError("root", { message })
      } else form.setError("root", { message })
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => !isSubmitting && onOpenChange(next)}
    >
      <DialogContent className="sm:max-w-lg">
        <form
          onSubmit={form.handleSubmit(onSubmit)}
          noValidate
          className="contents"
        >
          <DialogHeader>
            <DialogTitle>
              {editing
                ? t("aliases.editTitle", { name: alias.name })
                : t("aliases.createTitle")}
            </DialogTitle>
            <DialogDescription>{t("aliases.dialogHint")}</DialogDescription>
          </DialogHeader>
          <FieldGroup>
            <Field data-invalid={!!errors.name || undefined}>
              <FieldLabel htmlFor="alias-name">{t("aliases.name")}</FieldLabel>
              <Input
                id="alias-name"
                autoComplete="off"
                spellCheck={false}
                placeholder="nas"
                readOnly={editing}
                className={
                  editing ? "font-mono text-muted-foreground" : "font-mono"
                }
                aria-invalid={!!errors.name}
                {...form.register("name")}
              />
              {errors.name ? (
                <FieldError errors={[errors.name]} />
              ) : (
                !editing && (
                  <FieldDescription>{t("aliases.nameHint")}</FieldDescription>
                )
              )}
            </Field>
            <Field data-invalid={!!errors.address || undefined}>
              <FieldLabel htmlFor="alias-address">
                {t("aliases.address")}
              </FieldLabel>
              <Input
                id="alias-address"
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                placeholder="192.168.1.20"
                aria-invalid={!!errors.address}
                {...form.register("address")}
              />
              {errors.address ? (
                <FieldError errors={[errors.address]} />
              ) : (
                <FieldDescription>
                  {t(
                    perNode
                      ? "aliases.addressHint"
                      : "aliases.addressStandaloneHint"
                  )}
                </FieldDescription>
              )}
            </Field>
            {perNode &&
              list.nodes.map((node, index) => {
                const error = errors.nodeAddresses?.[index]
                const id = `alias-node-${index}`
                return (
                  <Field key={node.id} data-invalid={!!error || undefined}>
                    <FieldLabel htmlFor={id}>
                      {t(
                        node.self
                          ? "aliases.nodeAddressSelf"
                          : "aliases.nodeAddress",
                        { node: node.id || t("aliases.thisNode") }
                      )}
                    </FieldLabel>
                    <Input
                      id={id}
                      autoComplete="off"
                      spellCheck={false}
                      className="font-mono"
                      placeholder={t("aliases.useDefault")}
                      aria-invalid={!!error}
                      {...form.register(`nodeAddresses.${index}`)}
                    />
                    <FieldError errors={[error]} />
                  </Field>
                )
              })}
            <Field data-invalid={!!errors.remark || undefined}>
              <FieldLabel htmlFor="alias-remark">
                {t("aliases.remark")}
              </FieldLabel>
              <Input
                id="alias-remark"
                autoComplete="off"
                aria-invalid={!!errors.remark}
                {...form.register("remark")}
              />
              <FieldError errors={[errors.remark, errors.root]} />
            </Field>
          </FieldGroup>
          <DialogFooter>
            <DialogClose
              render={
                <Button
                  type="button"
                  variant="outline"
                  disabled={isSubmitting}
                />
              }
            >
              {t("common.actions.cancel")}
            </DialogClose>
            <Button type="submit" disabled={isSubmitting}>
              {isSubmitting && <Spinner data-icon="inline-start" />}
              {editing ? t("common.actions.save") : t("common.actions.create")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
