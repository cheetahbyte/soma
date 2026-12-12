import Scritto from "@scritto/react"

import type { Dashboard } from "@/lib/api"
import { cn } from "@/lib/utils"

const deltaTone = {
  good: "text-success",
  bad: "text-destructive",
  "": "text-muted-foreground",
} as const

export const surfaceCard =
  "rounded-2xl bg-card shadow-[0_1px_2px_rgb(0_0_0/0.04),0_0_0_1px_rgb(0_0_0/0.06)] dark:shadow-[inset_0_1px_0_rgb(255_255_255/0.045),0_1px_2px_rgb(0_0_0/0.4),0_0_0_1px_rgb(255_255_255/0.065)]"

export function Summary({ dashboard: d }: { dashboard: Dashboard }) {
  const [cost, ...rest] = d.tiles
  const hasDelta = d.tiles.some((t) => t.delta)

  return (
    <section
      aria-label="Summary"
      className={cn(
        surfaceCard,
        "rise-in grid grid-cols-2 divide-y divide-border/70 overflow-hidden tabular-nums lg:grid-cols-[1.55fr_repeat(4,1fr)] lg:divide-x lg:divide-y-0",
      )}
      style={{ animationDelay: "70ms" }}
    >
      <div className="col-span-2 flex flex-col px-5 py-5 lg:col-span-1 lg:px-6 lg:py-5">
        <span className="text-xs text-muted-foreground">Estimated cost</span>
        <div className="mt-auto pt-3">
          <div className="text-[36px] leading-none font-medium tracking-[-0.035em] text-foreground">
            <Scritto value={cost.value} />
          </div>
          {hasDelta && (
            <div className="mt-2 min-h-4 text-xs text-muted-foreground">
              {cost.delta && (
                <>
                  <Scritto value={cost.delta} className={cn("font-medium", deltaTone[cost.tone])} />{" "}
                  <span className="text-muted-foreground/75">vs prior {d.days}d</span>
                </>
              )}
            </div>
          )}
        </div>
      </div>

      {rest.map((t) => (
        <div key={t.label} className="flex flex-col px-5 py-5 lg:px-6 lg:py-5">
          <span className="text-xs text-muted-foreground">{t.label}</span>
          <div className="mt-auto pt-3">
            <div className="text-[22px] leading-none font-medium tracking-[-0.025em] text-foreground">
              <Scritto value={t.value} />
            </div>
            {hasDelta && (
              <div className={cn("mt-2 min-h-4 text-xs font-medium", deltaTone[t.tone])}>
                {t.delta && <Scritto value={t.delta} />}
              </div>
            )}
          </div>
        </div>
      ))}
    </section>
  )
}
