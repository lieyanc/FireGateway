import { GitCommitHorizontalIcon } from "lucide-react"
import Markdown from "react-markdown"

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { useI18n } from "@/i18n"

function isSafeExternalURL(href?: string): string | null {
  if (!href) return null
  try {
    const parsed = new URL(href)
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      return parsed.toString()
    }
  } catch {
    return null
  }
  return null
}

export function ReleaseNotes({ notes }: { notes: string }) {
  const { t } = useI18n()

  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-sm">
          <GitCommitHorizontalIcon className="size-4 text-muted-foreground" />
          {t("settings.update.releaseNotes")}
        </CardTitle>
        <CardDescription>
          {t("settings.update.releaseNotesDescription")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <div
          role="region"
          aria-label={t("settings.update.releaseNotes")}
          tabIndex={0}
          className="max-h-72 overflow-y-auto overscroll-contain rounded-sm pr-2 outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <div className="flex flex-col gap-3 text-sm leading-relaxed wrap-anywhere [&_blockquote]:border-l-2 [&_blockquote]:pl-3 [&_code]:rounded [&_code]:bg-muted [&_code]:px-1.5 [&_code]:py-0.5 [&_code]:font-mono [&_code]:text-xs [&_h1]:font-semibold [&_h2]:font-semibold [&_h3]:pt-2 [&_h3]:font-medium [&_h4]:font-medium [&_li]:pl-1 [&_li::marker]:text-muted-foreground [&_ol]:list-decimal [&_ol]:pl-4 [&_p]:text-muted-foreground [&_pre]:overflow-x-auto [&_pre]:rounded-md [&_pre]:bg-muted [&_pre]:p-3 [&_ul]:flex [&_ul]:list-disc [&_ul]:flex-col [&_ul]:gap-2 [&_ul]:pl-4">
            <Markdown
              skipHtml
              disallowedElements={["img"]}
              components={{
                a: ({ href, children }) => {
                  const safeHref = isSafeExternalURL(href)
                  if (!safeHref) return <span>{children}</span>
                  return (
                    <a
                      href={safeHref}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="rounded-sm text-primary underline decoration-primary/30 underline-offset-4 hover:decoration-primary focus-visible:outline-2 focus-visible:outline-ring"
                    >
                      {children}
                    </a>
                  )
                },
              }}
            >
              {notes}
            </Markdown>
          </div>
        </div>
      </CardContent>
    </Card>
  )
}
