import Scritto from "@scritto/react"
import type { Dashboard } from "@/lib/api"
import { cn } from "@/lib/utils"

export const surfaceCard = "rounded-xl border bg-card"

export function Summary({ dashboard: d }: { dashboard: Dashboard }) {
  const comparison = d.days === 1 ? "yesterday so far" : `prior ${d.days} days`
  return (
    <section
      aria-label="Summary"
      className={cn(surfaceCard, "grid grid-cols-2 tabular-nums lg:grid-cols-[1.25fr_repeat(4,1fr)]")}
    >
      {d.tiles.map((t, i) => (
        <div
          key={t.label}
          className={cn(
            "flex flex-col gap-1 px-4 py-4 sm:px-6",
            i === 0 ? "col-span-2 lg:col-span-1" : "border-t even:max-lg:border-r lg:border-t-0 lg:border-l",
          )}
        >
          <span className="text-[13px] text-muted-foreground">{i === 0 ? "Estimated cost" : t.label}</span>
          <span className="text-2xl font-medium tracking-tight">
            <Scritto value={t.value} />
          </span>
          {t.delta && (
            <div className="text-xs text-muted-foreground" title={`Compared with ${comparison}`}>
              <span className={cn(t.tone === "bad" && "text-destructive")}>{t.delta}</span>
              {i === 0 && ` vs ${comparison}`}
            </div>
          )}
        </div>
      ))}
    </section>
  )
}
