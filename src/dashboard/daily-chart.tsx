import { useId, useMemo, useState } from "react"
import { Bar, BarChart, CartesianGrid, Cell, ReferenceLine, XAxis, YAxis } from "recharts"

import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart"
import type { Dashboard, Day } from "@/lib/api"
import { cn } from "@/lib/utils"
import { surfaceCard } from "./summary"

type Chart = NonNullable<Dashboard["chart"]>

const weekday = new Intl.DateTimeFormat("en-GB", { weekday: "short", timeZone: "UTC" })
const dayMonth = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone: "UTC" })

// Daily cost (or tokens) per person, stacked in the people list's order.
export function DailyChart({ dashboard: d, chart }: { dashboard: Dashboard; chart: Chart }) {
  const uid = useId().replace(/:/g, "")
  const [hoveredDay, setHoveredDay] = useState<number | null>(null)
  const [legendSnapshot, setLegendSnapshot] = useState<Dashboard["people"]>([])
  if (!d.mine && d.people !== legendSnapshot) {
    setLegendSnapshot(d.people)
  }
  const legendPeople = !d.mine ? d.people : legendSnapshot

  const config: ChartConfig = Object.fromEntries(d.people.map((p) => [p.name, { label: p.name, color: p.color }]))
  const tickLabels = new Map(chart.ticks.map((t) => [t.value, t.label]))
  const byDate = new Map(chart.days.map((day) => [day.date, day]))
  const xLabel = (date: string) => (d.days <= 7 ? weekday : dayMonth).format(new Date(date))

  // Flatten per-person values into stable keys (s0, s1, ...) so Recharts animates
  // smoothly when switching views/ranges without re-triggering on hover.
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
    <section className={cn(surfaceCard, "rise-in flex flex-col p-5 md:p-6")} style={{ animationDelay: "140ms" }}>
      <div className="mb-5 flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="text-[13px] font-medium tracking-[-0.01em] text-foreground">Daily {d.metric}</h2>
        {peakDay && (
          <span className="text-xs text-muted-foreground tabular-nums">
            Peak <span className="font-medium text-foreground">{peakDay.total}</span>
            <span className="text-muted-foreground/60"> · {peakDay.label}</span>
          </span>
        )}
      </div>

      <ChartContainer config={config} className="aspect-auto h-64 w-full flex-none">
        <BarChart
          data={rows}
          margin={{ top: 6, right: 0, bottom: 0, left: 0 }}
          barCategoryGap="24%"
          onMouseMove={(state) => {
            const idx = typeof state?.activeTooltipIndex === "number" ? state.activeTooltipIndex : null
            setHoveredDay(idx)
          }}
          onMouseLeave={() => setHoveredDay(null)}
        >
          <defs>
            {d.people.map((p, idx) => (
              <linearGradient key={p.name} id={`bar-${uid}-${idx}`} x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stopColor={p.color} stopOpacity={0.95} />
                <stop offset="100%" stopColor={p.color} stopOpacity={0.55} />
              </linearGradient>
            ))}
          </defs>
          <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 4" syncWithTicks />
          <ReferenceLine y={0} stroke="var(--border)" strokeOpacity={1} />
          <YAxis
            orientation="right"
            width={44}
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
            minTickGap={28}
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
                      {byDate.get((item.payload as Day).date)?.shown[String(name)]}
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
              maxBarSize={28}
              radius={pIdx === d.people.length - 1 ? [4, 4, 0, 0] : [0, 0, 0, 0]}
              animationDuration={280}
              animationEasing="ease-out"
            >
              {chart.days.map((day, idx) => (
                <Cell
                  key={day.date}
                  fill={`url(#bar-${uid}-${pIdx})`}
                  fillOpacity={hoveredDay === null || hoveredDay === idx ? 1 : 0.25}
                  className="transition-[fill-opacity] duration-150"
                />
              ))}
            </Bar>
          ))}
        </BarChart>
      </ChartContainer>

      {legendPeople.length > 0 && (
        <div
          aria-hidden={d.mine}
          className={cn(
            "grid transition-[grid-template-rows,opacity,margin] duration-300 ease-[cubic-bezier(0.23,1,0.32,1)]",
            d.mine ? "pointer-events-none mt-0 grid-rows-[0fr] opacity-0" : "mt-5 grid-rows-[1fr] opacity-100",
          )}
        >
          <div className="overflow-hidden">
            <div className="flex flex-wrap items-center gap-x-5 gap-y-1.5 border-t border-border/50 pt-3.5 text-xs tabular-nums">
              {legendPeople.map((p) => (
                <span key={p.name} className="inline-flex items-center gap-1.5">
                  <span className="size-2 shrink-0 rounded-full" style={{ background: p.color }} />
                  <span className="font-medium text-foreground">{p.name}</span>
                  <span className="text-muted-foreground/50">·</span>
                  <span className="text-muted-foreground">{d.metric === "cost" ? p.cost : p.tokens}</span>
                </span>
              ))}
            </div>
          </div>
        </div>
      )}
    </section>
  )
}
