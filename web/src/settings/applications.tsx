import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"

import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { surfaceCard } from "@/dashboard/summary"
import { type Application, applicationsQuery, revokeApplication } from "@/lib/account"
import { cn } from "@/lib/utils"

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" })
const date = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" })

const access = (scope: string | undefined) => {
  if (!scope) return "Full access"
  if (scope === "inference") return "Inference only"
  if (scope === "usage:read") return "Usage reports only"
  return scope
}

export function Applications() {
  const query = useQuery(applicationsQuery)
  return (
    <section aria-labelledby="applications" className={cn(surfaceCard, "overflow-hidden")}>
      <div className="p-5 sm:p-6">
        <h2 id="applications" className="text-sm font-medium">
          Connected applications
        </h2>
        <p className="mt-1 text-[13px] text-pretty text-muted-foreground">
          Each device has its own access. Revoking one doesn't affect the others.
        </p>
      </div>
      {query.error && (
        <p role="alert" className="px-5 pb-5 text-[13px] text-destructive sm:px-6">
          {query.error.message}
        </p>
      )}
      {query.isPending && <Skeleton className="mx-5 mb-5 h-16 sm:mx-6" />}
      {query.data?.length === 0 && (
        <p className="px-5 pb-5 text-[13px] text-muted-foreground sm:px-6">No connected applications.</p>
      )}
      <ul className="divide-y divide-border/50">
        {query.data?.map((app) => (
          <Row key={app.id} app={app} />
        ))}
      </ul>
    </section>
  )
}

function Row({ app }: { app: Application }) {
  const [confirming, setConfirming] = useState(false)
  const client = useQueryClient()
  const revoke = useMutation({
    mutationFn: () => revokeApplication(app.id),
    onSuccess: () => client.invalidateQueries({ queryKey: applicationsQuery.queryKey }),
  })
  const name = app.label || app.client
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-3 px-5 py-3.5 first:border-t first:border-border/50 sm:px-6">
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-medium" title={app.id}>
          <bdi>{name}</bdi>
        </p>
        <p className="mt-0.5 text-xs text-pretty text-muted-foreground tabular-nums">
          {app.label && (
            <>
              <bdi>{app.client}</bdi> ·{" "}
            </>
          )}
          {access(app.scope)} · Connected {date.format(new Date(app.created))} ·{" "}
          {app.lastUsed ? `Last active ${dateTime.format(new Date(app.lastUsed))}` : "No activity recorded"}
        </p>
        {revoke.error && (
          <p role="alert" className="mt-1 text-xs text-destructive">
            {revoke.error.message}
          </p>
        )}
      </div>
      {confirming ? (
        <div className="flex gap-2">
          <Button variant="ghost" disabled={revoke.isPending} onClick={() => setConfirming(false)}>
            Cancel
          </Button>
          <Button
            variant="destructive"
            aria-label={`Confirm revoking ${name}`}
            disabled={revoke.isPending}
            onClick={() => revoke.mutate()}
          >
            Revoke access
          </Button>
        </div>
      ) : (
        <Button variant="outline" aria-label={`Revoke ${name}`} onClick={() => setConfirming(true)}>
          Revoke
        </Button>
      )}
    </li>
  )
}
