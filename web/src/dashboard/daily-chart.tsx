import { useMemo, useState } from "react"
import { Bar, BarChart, CartesianGrid, ReferenceLine, XAxis, YAxis } from "recharts"

import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart"
import type { Dashboard, Day } from "@/lib/api"
import { cn } from "@/lib/utils"
import { surfaceCard } from "./summary"

type Chart = NonNullable<Dashboard["chart"]>

const weekday = new Intl.DateTimeFormat("en-GB", { weekday: "short", timeZone: "UTC" })
const dayMonth = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone: "UTC" })

// Daily cost (or tokens) per person, stacked in the people list's order.
export function DailyChart({ dashboard: d, chart }: { dashboard: Dashboard; chart: Chart }) {
  const [selected, setSelected] = useState<string | null>(null)
  const highlight = !d.mine && d.people.some((p) => p.name === selected) ? selected : null
  const config: ChartConfig = Object.fromEntries(d.people.map((p) => [p.name, { label: p.name, color: p.color }]))
  const tickLabels = new Map(chart.ticks.map((t) => [t.value, t.label]))

  const xLabel = (date: string) =>
    d.days === 1 ? date.slice(11) : (d.days <= 7 ? weekday : dayMonth).format(new Date(date))

  const rows = useMemo(
    () =>
      chart.days.map((day) => {
        const flat: Record<string, unknown> = { ...day }
        d.people.forEach((p, idx) => {
          flat[`s${idx}`] = day.values[p.name]
        })
        return flat
      }),
    [chart.days, d.people],
  )

  const peakDay = chart.days.reduce<Day | undefined>((best, day) => {
    const sum = Object.values(day.values).reduce((a, b) => a + b, 0)
    const bestSum = best ? Object.values(best.values).reduce((a, b) => a + b, 0) : -1
    return sum > bestSum ? day : best
  }, undefined)

  return (
    <section className={cn(surfaceCard, "grid min-w-0")}>
      <div className="min-w-0 p-5 sm:p-6">
        <div className="mb-5 flex flex-wrap items-baseline justify-between gap-2">
          <h2 className="text-sm font-medium tracking-tight text-foreground">
            {d.days === 1 ? "Hourly" : "Daily"} {d.metric}
          </h2>
          {peakDay && (
            <span className="text-xs text-muted-foreground tabular-nums">
              Peak <span className="font-medium text-foreground">{peakDay.total}</span>
              <span className="text-muted-foreground"> · {peakDay.label}</span>
            </span>
          )}
        </div>

        <ChartContainer config={config} className="aspect-auto h-52 sm:h-56 w-full flex-none">
          <BarChart data={rows} margin={{ top: 6, right: 0, bottom: 0, left: 0 }} barCategoryGap="24%">
            <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 4" syncWithTicks />
            <ReferenceLine y={0} stroke="var(--border)" strokeOpacity={1} />
            <YAxis
              orientation="left"
              width={38}
              domain={[0, chart.top]}
              ticks={chart.ticks.map((t) => t.value)}
              tickFormatter={(v: number) => tickLabels.get(v) ?? ""}
              axisLine={false}
              tickLine={false}
              tickMargin={8}
              tick={{ fontSize: 11 }}
            />
            <XAxis
              dataKey="date"
              tickFormatter={xLabel}
              tickLine={false}
              axisLine={false}
              minTickGap={18}
              tickMargin={10}
              tick={{ fontSize: 11 }}
            />
            <ChartTooltip
              cursor={{ fill: "var(--foreground)", fillOpacity: 0.04, radius: 6 }}
              content={
                <ChartTooltipContent
                  className="min-w-44 rounded-xl border border-border bg-popover/95 px-3 py-2 shadow-[0_8px_24px_rgb(0_0_0/0.1)] backdrop-blur-md dark:shadow-[inset_0_1px_0_rgb(255_255_255/0.06),0_12px_32px_rgb(0_0_0/0.55)]"
                  labelFormatter={(_, payload) => {
                    const day = payload[0]?.payload as Day | undefined
                    return (
                      day && (
                        <div className="mb-1 flex items-center justify-between gap-6 border-b border-border/60 pb-1.5">
                          <span className="text-xs font-normal text-muted-foreground">{day.label}</span>
                          <span className="text-xs font-medium text-foreground tabular-nums">{day.total}</span>
                        </div>
                      )
                    )
                  }}
                  formatter={(_, name, item) => (
                    <>
                      <span className="size-2 shrink-0 rounded-full" style={{ background: item.color }} />
                      <span className="flex-1 text-muted-foreground">{name}</span>
                      <span className="font-medium text-foreground tabular-nums">
                        {(item.payload as Day).shown[String(name)]}
                      </span>
                    </>
                  )}
                />
              }
            />
            {d.people.map((p, pIdx) => (
              <Bar
                key={p.name}
                name={p.name}
                dataKey={`s${pIdx}`}
                stackId="day"
                fill={p.color}
                maxBarSize={44}
                fillOpacity={highlight && highlight !== p.name ? 0.18 : 1}
                className="motion-safe:transition-[fill-opacity]"
                radius={pIdx === d.people.length - 1 ? [4, 4, 0, 0] : [0, 0, 0, 0]}
                isAnimationActive={false}
              />
            ))}
          </BarChart>
        </ChartContainer>
      </div>
      {!d.mine && (
        <div className="flex flex-wrap gap-x-3 gap-y-1 px-4 pb-4">
          {d.people.map((p) => (
            <button
              type="button"
              key={p.name}
              aria-pressed={highlight === p.name}
              title={`Highlight ${p.name} in the chart`}
              onClick={() => setSelected(highlight === p.name ? null : p.name)}
              className="inline-flex items-center gap-2 rounded-md p-2 text-xs hover:bg-muted aria-pressed:bg-secondary"
            >
              <span className="size-2 rounded-full" style={{ background: p.color }} />
              {p.name}
              <span className="text-muted-foreground">{d.metric === "cost" ? p.cost : p.tokens}</span>
            </button>
          ))}
        </div>
      )}{" "}
    </section>
  )
}
