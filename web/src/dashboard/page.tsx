import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { getRouteApi } from "@tanstack/react-router"

import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { dashboardQuery } from "@/lib/api"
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
  return (
    <div className="min-h-screen bg-background">
      <main className="mx-auto flex max-w-6xl flex-col gap-5 px-4 pb-12 md:px-8">
        {d ? (
          <Header dashboard={d} fetching={query.isFetching} onRefresh={() => query.refetch()} />
        ) : (
          !query.isError && <Skeleton className="h-36 w-full rounded-lg" />
        )}

        {query.isError && !d && (
          <div className={cn(surfaceCard, "mt-6 py-16")}>
            <Empty>
              <EmptyHeader>
                <EmptyTitle>Could not load usage</EmptyTitle>
                <EmptyDescription>{query.error.message}</EmptyDescription>
              </EmptyHeader>
              <Button variant="outline" onClick={() => query.refetch()}>
                Try again
              </Button>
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
                  {d.mine ? "You haven't used Soma" : "No usage"}{" "}
                  {d.days === 1 ? "today" : `in the last ${d.days} days`}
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
            {d.mine ? (
              <section className={cn(surfaceCard, "overflow-hidden")}>
                <h2 className="px-5 py-4 text-sm font-medium sm:px-6">Models</h2>
                <ModelsTable models={d.models} />
              </section>
            ) : (
              <Tabs defaultValue="models" className="gap-3">
                <TabsList aria-label="Usage details" className="usage-switch">
                  <TabsTrigger value="models" className="px-3 text-[13px]">
                    Models
                  </TabsTrigger>
                  <TabsTrigger value="people" className="px-3 text-[13px]">
                    People
                  </TabsTrigger>
                </TabsList>
                <TabsContent value="models" className={cn(surfaceCard, "usage-panel overflow-hidden border-t-0")}>
                  <ModelsTable models={d.models} />
                </TabsContent>
                <TabsContent value="people" className={cn(surfaceCard, "usage-panel overflow-hidden border-t-0")}>
                  <PeopleTable dashboard={d} />
                </TabsContent>
              </Tabs>
            )}
          </>
        )}

        {d && (
          <footer className="text-xs leading-relaxed text-muted-foreground">
            <div className="flex flex-col gap-0.5">
              <p>Costs are list-price estimates; subscriptions are billed differently. Times are server time.</p>
              {d.notes.map((n) => (
                <p key={n}>{n}</p>
              ))}
            </div>
          </footer>
        )}
      </main>
    </div>
  )
}
