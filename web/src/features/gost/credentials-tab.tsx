import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import {
  KeyRoundIcon,
  PlusIcon,
  RefreshCwIcon,
  Share2Icon,
  Trash2Icon,
} from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/common/confirm-dialog"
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
import {
  Dialog,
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
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ExportFireXDialog } from "@/features/gost/export-dialog"
import { useI18n } from "@/i18n"
import { api } from "@/lib/api"
import { toastError } from "@/lib/errors"
import { qk, useGostCredentials } from "@/lib/queries"
import type { GostCredential, GostCredentialSecretResult } from "@/lib/types"

export function CredentialsTab() {
  const { t, fmt } = useI18n()
  const queryClient = useQueryClient()
  const credsQ = useGostCredentials()

  const [createOpen, setCreateOpen] = React.useState(false)
  const [username, setUsername] = React.useState("")
  const [password, setPassword] = React.useState("")
  const [remark, setRemark] = React.useState("")
  const [secretResult, setSecretResult] =
    React.useState<GostCredentialSecretResult | null>(null)
  const [exporting, setExporting] = React.useState<GostCredential | null>(null)
  const [rotating, setRotating] = React.useState<GostCredential | null>(null)
  const [deleting, setDeleting] = React.useState<GostCredential | null>(null)

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: qk.gostCredentials })
    void queryClient.invalidateQueries({ queryKey: qk.gostStatus })
  }

  const create = useMutation({
    mutationFn: () =>
      api.gost.createCredential({
        username: username.trim() || undefined,
        password: password || undefined,
        remark: remark.trim() || undefined,
      }),
    onSuccess: (res) => {
      toast.success(
        t("gost.credentials.created", { name: res.item.username })
      )
      setCreateOpen(false)
      setUsername("")
      setPassword("")
      setRemark("")
      setSecretResult(res)
      invalidate()
    },
    onError: (err) => toastError(err, t),
  })

  const toggle = useMutation({
    mutationFn: (cred: GostCredential) =>
      api.gost.updateCredential(cred.id, { enabled: !cred.enabled }),
    onSuccess: () => {
      toast.success(t("gost.credentials.toggled"))
      invalidate()
    },
    onError: (err) => toastError(err, t),
  })

  const rotate = useMutation({
    mutationFn: (cred: GostCredential) => api.gost.rotateCredential(cred.id),
    onSuccess: (res) => {
      toast.success(
        t("gost.credentials.rotated", { name: res.item.username })
      )
      setRotating(null)
      setSecretResult(res)
      invalidate()
    },
    onError: (err) => toastError(err, t),
  })

  const remove = useMutation({
    mutationFn: (cred: GostCredential) => api.gost.deleteCredential(cred.id),
    onSuccess: (_data, cred) => {
      toast.success(t("gost.credentials.deleted", { name: cred.username }))
      setDeleting(null)
      invalidate()
    },
    onError: (err) => toastError(err, t),
  })

  if (credsQ.isError) {
    return (
      <QueryError error={credsQ.error} onRetry={() => void credsQ.refetch()} />
    )
  }

  const items = credsQ.data ?? []

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader>
          <CardTitle>{t("gost.credentials.title")}</CardTitle>
          <CardDescription>{t("gost.credentials.description")}</CardDescription>
          <CardAction>
            <Button size="sm" onClick={() => setCreateOpen(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("gost.actions.addCredential")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent>
          {credsQ.isPending ? (
            <Skeleton className="h-40 w-full" />
          ) : items.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <KeyRoundIcon />
                </EmptyMedia>
                <EmptyTitle>{t("gost.credentials.empty")}</EmptyTitle>
                <EmptyDescription>
                  {t("gost.credentials.emptyHint")}
                </EmptyDescription>
              </EmptyHeader>
              <EmptyContent>
                <Button size="sm" onClick={() => setCreateOpen(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {t("gost.actions.addCredential")}
                </Button>
              </EmptyContent>
            </Empty>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("gost.credentials.username")}</TableHead>
                  <TableHead>{t("gost.credentials.remark")}</TableHead>
                  <TableHead>{t("gost.credentials.status")}</TableHead>
                  <TableHead>{t("gost.credentials.updated")}</TableHead>
                  <TableHead className="text-right">
                    {t("common.actions.more")}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((cred) => (
                  <TableRow key={cred.id}>
                    <TableCell className="font-mono text-sm">
                      {cred.username}
                    </TableCell>
                    <TableCell className="text-sm text-muted-foreground">
                      {cred.remark || "—"}
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <Switch
                          checked={cred.enabled}
                          disabled={toggle.isPending}
                          onCheckedChange={() => toggle.mutate(cred)}
                        />
                        <Badge
                          variant={cred.enabled ? "default" : "secondary"}
                        >
                          {cred.enabled
                            ? t("gost.credentials.enabled")
                            : t("gost.credentials.disabled")}
                        </Badge>
                      </div>
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground">
                      {fmt.shortDateTime(cred.updatedAt)}
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-1.5">
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() => setExporting(cred)}
                        >
                          <Share2Icon data-icon="inline-start" />
                          {t("gost.actions.exportFireX")}
                        </Button>
                        <Button
                          size="icon-sm"
                          variant="outline"
                          title={t("gost.actions.rotatePassword")}
                          disabled={rotate.isPending}
                          onClick={() => setRotating(cred)}
                        >
                          <RefreshCwIcon />
                        </Button>
                        <Button
                          size="icon-sm"
                          variant="outline"
                          title={t("common.actions.delete")}
                          onClick={() => setDeleting(cred)}
                        >
                          <Trash2Icon />
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t("gost.credentials.createTitle")}</DialogTitle>
            <DialogDescription>
              {t("gost.credentials.createDesc")}
            </DialogDescription>
          </DialogHeader>
          <form
            onSubmit={(e) => {
              e.preventDefault()
              create.mutate()
            }}
            className="space-y-4"
          >
            <div className="space-y-1.5">
              <Label htmlFor="cred-user">
                {t("gost.credentials.username")}
              </Label>
              <Input
                id="cred-user"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder={t("gost.credentials.usernamePlaceholder")}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="cred-pass">
                {t("gost.credentials.password")}
              </Label>
              <Input
                id="cred-pass"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={t("gost.credentials.passwordPlaceholder")}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="cred-remark">
                {t("gost.credentials.remark")}
              </Label>
              <Input
                id="cred-remark"
                value={remark}
                onChange={(e) => setRemark(e.target.value)}
                placeholder={t("gost.credentials.remarkPlaceholder")}
              />
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                onClick={() => setCreateOpen(false)}
              >
                {t("common.actions.cancel")}
              </Button>
              <Button type="submit" disabled={create.isPending}>
                {create.isPending
                  ? t("common.actions.saving")
                  : t("common.actions.create")}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <Dialog
        open={secretResult !== null}
        onOpenChange={(open) => {
          if (!open) setSecretResult(null)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t("gost.credentials.secretOnceTitle")}</DialogTitle>
            <DialogDescription>
              {t("gost.credentials.secretOnceHint")}
            </DialogDescription>
          </DialogHeader>
          {secretResult && (
            <div className="space-y-3">
              <div className="flex items-center justify-between gap-2 rounded-lg border p-2.5">
                <div className="min-w-0">
                  <div className="text-xs text-muted-foreground">
                    {t("gost.credentials.username")}
                  </div>
                  <div className="truncate font-mono text-sm">
                    {secretResult.item.username}
                  </div>
                </div>
                <CopyButton value={secretResult.item.username} />
              </div>
              <div className="flex items-center justify-between gap-2 rounded-lg border p-2.5">
                <div className="min-w-0">
                  <div className="text-xs text-muted-foreground">
                    {t("gost.credentials.password")}
                  </div>
                  <div className="truncate font-mono text-sm">
                    {secretResult.password}
                  </div>
                </div>
                <CopyButton value={secretResult.password} />
              </div>
            </div>
          )}
          <DialogFooter>
            {secretResult && (
              <Button
                variant="outline"
                onClick={() => {
                  const item = secretResult.item
                  setSecretResult(null)
                  setExporting(item)
                }}
              >
                <Share2Icon data-icon="inline-start" />
                {t("gost.actions.exportFireX")}
              </Button>
            )}
            <Button onClick={() => setSecretResult(null)}>
              {t("common.actions.close")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ExportFireXDialog
        key={exporting?.id ?? "closed"}
        credential={exporting}
        onClose={() => setExporting(null)}
      />

      <ConfirmDialog
        open={rotating !== null}
        onOpenChange={(open) => {
          if (!open) setRotating(null)
        }}
        title={
          rotating
            ? t("gost.credentials.rotateConfirm", { name: rotating.username })
            : ""
        }
        description={t("gost.credentials.rotateConfirmHint")}
        confirmLabel={t("gost.actions.rotatePassword")}
        onConfirm={() =>
          rotating ? rotate.mutateAsync(rotating) : undefined
        }
      />

      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null)
        }}
        title={
          deleting
            ? t("gost.credentials.deleteConfirm", { name: deleting.username })
            : ""
        }
        description={t("gost.credentials.deleteConfirmHint")}
        confirmLabel={t("common.actions.delete")}
        destructive
        onConfirm={() =>
          deleting ? remove.mutateAsync(deleting) : undefined
        }
      />
    </div>
  )
}
