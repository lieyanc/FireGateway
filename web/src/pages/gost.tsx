import { useNavigate, useParams } from "react-router"
import {
  FileKey2Icon,
  KeyRoundIcon,
  ServerIcon,
  ShieldCheckIcon,
  type LucideIcon,
} from "lucide-react"

import { PageContainer, PageHeader } from "@/components/common/page-header"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { AclTab } from "@/features/gost/acl-tab"
import { CredentialsTab } from "@/features/gost/credentials-tab"
import { OverviewTab } from "@/features/gost/overview-tab"
import { TlsLogsTab } from "@/features/gost/tls-logs-tab"
import { useI18n } from "@/i18n"
import { useAuthState, useSession } from "@/lib/queries"
import NotFoundPage from "@/pages/not-found"

type Tab = "overview" | "credentials" | "acl" | "tls"

const TABS: { value: Tab; icon: LucideIcon; Content: () => React.ReactNode }[] =
  [
    { value: "overview", icon: ServerIcon, Content: OverviewTab },
    { value: "credentials", icon: KeyRoundIcon, Content: CredentialsTab },
    { value: "acl", icon: ShieldCheckIcon, Content: AclTab },
    { value: "tls", icon: FileKey2Icon, Content: TlsLogsTab },
  ]

function isTab(value: string | undefined): value is Tab {
  return TABS.some((tab) => tab.value === value)
}

export default function GostPage() {
  const { t } = useI18n()
  const navigate = useNavigate()
  const params = useParams()
  const auth = useAuthState()
  const { isAdmin } = useSession()
  const tab: Tab = isTab(params.tab) ? params.tab : "overview"

  if (!auth.data?.role) return null
  if (!isAdmin) return <NotFoundPage />

  return (
    <PageContainer className="max-w-5xl">
      <PageHeader title={t("gost.title")} description={t("gost.description")} />
      <Tabs
        value={tab}
        onValueChange={(value) => navigate(`/gost/${value}`, { replace: true })}
        className="gap-4"
      >
        <div className="-mx-4 overflow-x-auto px-4 pb-1 md:mx-0 md:px-0">
          <TabsList>
            {TABS.map(({ value, icon: Icon }) => (
              <TabsTrigger key={value} value={value} className="px-2.5">
                <Icon data-icon="inline-start" />
                {t(`gost.tabs.${value}`)}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
        {TABS.map(({ value, Content }) => (
          <TabsContent key={value} value={value}>
            <Content />
          </TabsContent>
        ))}
      </Tabs>
    </PageContainer>
  )
}
