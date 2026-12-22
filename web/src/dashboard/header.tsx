import { Link, useNavigate } from "@tanstack/react-router"
import { RefreshCw } from "lucide-react"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import type { Dashboard, DashboardSearch } from "@/lib/api"
import { cn } from "@/lib/utils"

export function Header({
  dashboard: d,
  fetching,
  onRefresh,
}: {
  dashboard: Dashboard
  fetching: boolean
  onRefresh: () => void
}) {
  const navigate = useNavigate({ from: "/" })
  const go = (search: Partial<DashboardSearch>) => navigate({ search: (prev) => ({ ...prev, ...search }) })
  const option = "h-8 px-2 text-[13px] text-muted-foreground aria-pressed:text-foreground sm:px-3"
  return (
    <header className="grid grid-cols-[1fr_auto] items-center gap-y-3 pt-6 sm:pt-8 lg:grid-cols-[1fr_auto_1fr]">
      <div className="flex flex-col sm:flex-row sm:items-baseline sm:gap-3">
        <h1 className="text-lg font-semibold tracking-tight">Soma usage</h1>
        <span className="text-xs text-muted-foreground sm:text-[13px]">{d.period}</span>
      </div>
      <div
        role="group"
        aria-label="Period"
        className="usage-switch justify-self-center max-lg:col-span-full max-lg:row-start-2"
      >
        {d.ranges.map((r) => (
          <Button
            key={r}
            className={option}
            variant="ghost"
            aria-pressed={d.days === r}
            onClick={() => go({ days: r as DashboardSearch["days"] })}
          >
            {r === 1 ? "Today" : `${r}d`}
          </Button>
        ))}
      </div>
      <div className="flex items-center justify-self-end gap-1 sm:gap-2">
        <Button
          variant="ghost"
          size="icon"
          aria-label="Refresh usage"
          title="Refresh usage"
          disabled={fetching}
          onClick={onRefresh}
        >
          <RefreshCw className={cn("text-muted-foreground", fetching && "motion-safe:animate-spin")} />
        </Button>
        <div role="group" aria-label="Whose usage" className="usage-switch">
          <Button className={option} variant="ghost" aria-pressed={!d.mine} onClick={() => go({ view: undefined })}>
            Everyone
          </Button>
          <Button className={option} variant="ghost" aria-pressed={d.mine} onClick={() => go({ view: "me" })}>
            Just me
          </Button>
        </div>
        <Link
          to="/settings"
          aria-label={`Account settings for ${d.viewer.name}`}
          title={`${d.viewer.name}: account settings`}
          className="rounded-full text-sm font-medium outline-none focus-visible:ring-3 focus-visible:ring-ring/50"
        >
          <Avatar className="size-8">
            {d.viewer.avatar && <AvatarImage src={d.viewer.avatar} alt="" referrerPolicy="no-referrer" />}
            <AvatarFallback className="bg-muted text-xs text-muted-foreground">{d.viewer.initials}</AvatarFallback>
          </Avatar>
        </Link>
      </div>
    </header>
  )
}
