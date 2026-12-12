import Scritto from "@scritto/react"

import type { Dashboard } from "@/lib/api"
import { cn } from "@/lib/utils"
import { surfaceCard } from "./summary"

// Both tables share the first four column widths so Cost, Tokens, and Requests align vertically.
const colName = "w-[30%]"
const colCost = "w-[11%]"
const colTokens = "w-[11%]"
const colRequests = "w-[10%]"

export function PeopleTable({ dashboard: d }: { dashboard: Dashboard }) {
  return (
    <section className={cn(surfaceCard, "overflow-hidden")}>
      <div className="flex items-baseline justify-between px-5 pt-5 pb-2 md:px-6">
        <h2 className="text-[13px] font-medium tracking-[-0.01em] text-foreground">People</h2>
        <span className="text-xs text-muted-foreground tabular-nums">{d.people.length} active</span>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full text-[13px] tabular-nums md:table-fixed">
          <thead>
            <tr className="border-b border-border/60 text-[11px] font-normal text-muted-foreground/75">
              <th className={cn(colName, "py-2.5 pr-4 pl-5 text-left font-normal md:pl-6")}>Person</th>
              <th className={cn(colCost, "px-3 py-2.5 text-right font-normal")}>Cost</th>
              <th className={cn(colTokens, "px-3 py-2.5 text-right font-normal")}>Tokens</th>
              <th className={cn(colRequests, "hidden px-3 py-2.5 text-right font-normal md:table-cell")}>Requests</th>
              <th className="px-3 py-2.5 text-left font-normal max-md:text-right">
                <span className="md:hidden">Share</span>
                <span className="max-md:hidden">Share of {d.metric}</span>
              </th>
              <th className="hidden w-[14%] py-2.5 pr-5 pl-3 text-right font-normal md:table-cell md:pr-6">
                Last active
              </th>
            </tr>
          </thead>
          <tbody className="divide-y divide-border/50">
            {d.people.map((p) => (
              <tr key={p.name} className="transition-colors duration-120 hover:bg-foreground/[0.025]">
                <td className="py-3.5 pr-4 pl-5 md:pl-6">
                  <span className="flex items-center gap-2.5">
                    <span className="size-2 shrink-0 rounded-full" style={{ background: p.color }} />
                    <span className="truncate font-medium text-foreground">{p.name}</span>
                  </span>
                </td>
                <td className="px-3 py-3.5 text-right font-medium text-foreground">
                  <Scritto value={p.cost} />
                </td>
                <td className="px-3 py-3.5 text-right text-muted-foreground">
                  <Scritto value={p.tokens} />
                </td>
                <td className="hidden px-3 py-3.5 text-right text-muted-foreground md:table-cell">
                  <Scritto value={p.requests} />
                </td>
                <td className="px-3 py-3.5 max-md:pr-5">
                  <div className="flex items-center justify-end gap-3 md:justify-start">
                    <div className="hidden h-1 flex-1 overflow-hidden rounded-full bg-foreground/[0.06] md:block dark:bg-white/[0.07]">
                      <div
                        className="h-full rounded-full transition-[width] duration-300 ease-[cubic-bezier(0.23,1,0.32,1)]"
                        style={{ width: `${Math.min(100, Math.max(0, p.share))}%`, background: p.color }}
                      />
                    </div>
                    <span className="w-[4ch] text-right text-xs text-muted-foreground">
                      <Scritto value={`${Math.round(p.share)}%`} />
                    </span>
                  </div>
                </td>
                <td className="hidden py-3.5 pr-5 pl-3 text-right text-xs text-muted-foreground md:table-cell md:pr-6">
                  <Scritto value={p.lastActive} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}

export function ModelsTable({ models }: { models: Dashboard["models"] }) {
  return (
    <section className={cn(surfaceCard, "rise-in overflow-hidden")} style={{ animationDelay: "280ms" }}>
      <div className="flex items-baseline justify-between px-5 pt-5 pb-2 md:px-6">
        <h2 className="text-[13px] font-medium tracking-[-0.01em] text-foreground">Models</h2>
        <span className="text-xs text-muted-foreground tabular-nums">{models.length}</span>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full text-[13px] tabular-nums md:table-fixed">
          <thead>
            <tr className="border-b border-border/60 text-[11px] font-normal text-muted-foreground/75">
              <th className={cn(colName, "py-2.5 pr-4 pl-5 text-left font-normal md:pl-6")}>Name</th>
              <th className={cn(colCost, "px-3 py-2.5 text-right font-normal")}>Cost</th>
              <th className={cn(colTokens, "px-3 py-2.5 text-right font-normal")}>Tokens</th>
              <th className={cn(colRequests, "hidden px-3 py-2.5 text-right font-normal md:table-cell")}>Requests</th>
              <th className="hidden w-[10%] px-3 py-2.5 text-right font-normal md:table-cell">Cache</th>
              <th className="hidden w-[10%] px-3 py-2.5 text-right font-normal md:table-cell">TTFT p50</th>
              <th className="hidden w-[9%] px-3 py-2.5 text-right font-normal md:table-cell">p95</th>
              <th className="w-[9%] py-2.5 pr-5 pl-3 text-right font-normal md:pr-6">Failed</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-border/50">
            {models.map((m) => (
              <tr
                key={`${m.upstream}/${m.model}`}
                className="transition-colors duration-120 hover:bg-foreground/[0.025]"
              >
                <td className="py-3.5 pr-4 pl-5 md:pl-6">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="truncate font-medium text-foreground">{m.model}</span>
                    <span className="rounded border border-border/80 px-1.5 py-0.5 text-[10px] leading-none text-muted-foreground/80">
                      {m.upstream}
                    </span>
                  </div>
                </td>
                <td className="px-3 py-3.5 text-right font-medium text-foreground">
                  <Scritto value={m.cost} />
                </td>
                <td className="px-3 py-3.5 text-right text-muted-foreground">
                  <Scritto value={m.tokens} />
                </td>
                <td className="hidden px-3 py-3.5 text-right text-muted-foreground md:table-cell">
                  <Scritto value={m.requests} />
                </td>
                <td className="hidden px-3 py-3.5 text-right text-muted-foreground md:table-cell">
                  <Scritto value={m.cacheHit} />
                </td>
                <td className="hidden px-3 py-3.5 text-right text-muted-foreground md:table-cell">
                  <Scritto value={m.ttft50} />
                </td>
                <td className="hidden px-3 py-3.5 text-right text-muted-foreground md:table-cell">
                  <Scritto value={m.ttft95} />
                </td>
                <td className="py-3.5 pr-5 pl-3 text-right md:pr-6">
                  <span
                    className={cn(
                      "inline-flex items-center justify-end gap-1.5",
                      m.alarm ? "font-medium text-destructive" : "text-muted-foreground",
                    )}
                  >
                    {m.alarm && <span className="size-1.5 rounded-full bg-destructive" />}
                    <Scritto value={m.failRate} />
                  </span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}
