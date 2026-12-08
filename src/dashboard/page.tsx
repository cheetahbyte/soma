import { useState } from "react"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { getRouteApi } from "@tanstack/react-router"

import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { type Dashboard, dashboardQuery } from "@/lib/api"
import { cn } from "@/lib/utils"
import { DailyChart } from "./daily-chart"
import { Header } from "./header"
import { Summary, surfaceCard } from "./summary"
import { ModelsTable, PeopleTable } from "./tables"

const route = getRouteApi("/")

export function DashboardPage() {
  const search = route.useSearch()
  // Keeping the last view while the next loads lets the numbers roll.
  const query = useQuery({ ...dashboardQuery(search), placeholderData: keepPreviousData })
  const d = query.data
  // Keep the last team snapshot so PeopleTable smoothly collapses instead of shrinking to 1 row first.
  const [teamSnapshot, setTeamSnapshot] = useState<Dashboard | null>(null)
  if (d && !d.mine && d !== teamSnapshot) {
    setTeamSnapshot(d)
  }
  const peopleData = d && !d.mine ? d : teamSnapshot

  return (
    <div className="min-h-screen bg-background">
      <main className="mx-auto flex max-w-6xl flex-col gap-5 px-5 pt-7 pb-18 md:px-8 md:pt-10">
        {d ? (
          <Header dashboard={d} fetching={query.isFetching} onRefresh={() => query.refetch()} />
        ) : (
          <Skeleton className="h-8 w-full rounded-lg" />
        )}

        {query.isError && !d && (
          <div className={cn(surfaceCard, "mt-6 py-16")}>
            <Empty>
              <EmptyHeader>
                <EmptyTitle>Could not load usage</EmptyTitle>
                <EmptyDescription>{query.error.message}</EmptyDescription>
              </EmptyHeader>
            </Empty>
          </div>
        )}

        {!d && !query.isError && (
          <div className="flex flex-col gap-5">
            <Skeleton className="h-32 w-full rounded-2xl" />
            <Skeleton className="h-80 w-full rounded-2xl" />
            <Skeleton className="h-56 w-full rounded-2xl" />
          </div>
        )}

        {d && d.people.length === 0 && (
          <div className={cn(surfaceCard, "mt-6 py-16")}>
            <Empty>
              <EmptyHeader>
                <EmptyTitle>
                  {d.mine ? "You haven't used Soma" : "No usage"} in the last {d.days} days
                </EmptyTitle>
                <EmptyDescription>Requests show up here as soon as a program sends one.</EmptyDescription>
              </EmptyHeader>
            </Empty>
          </div>
        )}

        {d && d.people.length > 0 && (
          <>
            <Summary dashboard={d} />
            {d.chart && <DailyChart dashboard={d} chart={d.chart} />}
            {peopleData && (
              <div
                aria-hidden={d.mine}
                className={cn(
                  "rise-in grid transition-[grid-template-rows,opacity,margin] duration-300 ease-[cubic-bezier(0.23,1,0.32,1)]",
                  d.mine ? "pointer-events-none -mt-5 grid-rows-[0fr] opacity-0" : "grid-rows-[1fr] opacity-100",
                )}
                style={{ animationDelay: "210ms" }}
              >
                <div className="overflow-hidden">
                  <div className="p-px">
                    <PeopleTable dashboard={peopleData} />
                  </div>
                </div>
              </div>
            )}
            <ModelsTable models={d.models} />
          </>
        )}

        {d && (
          <footer
            className="rise-in flex flex-wrap items-baseline justify-between gap-4 px-1 pt-2 text-xs text-muted-foreground/85"
            style={{ animationDelay: "340ms" }}
          >
            <div className="flex flex-col gap-0.5">
              <p>Costs are list-price estimates; subscriptions are billed differently. Times are server time.</p>
              {d.notes.map((n) => (
                <p key={n}>{n}</p>
              ))}
            </div>
            <p className="shrink-0">
              Signed in as <span className="font-medium text-foreground">{d.viewer.name}</span>.
            </p>
          </footer>
        )}
      </main>
    </div>
  )
}
