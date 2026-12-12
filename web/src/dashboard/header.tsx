import { useLayoutEffect, useRef, useState } from "react"
import Scritto from "@scritto/react"
import { useNavigate } from "@tanstack/react-router"
import { RefreshCwIcon } from "lucide-react"

import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { Dashboard, DashboardSearch } from "@/lib/api"
import { cn } from "@/lib/utils"

function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
  className,
}: {
  label: string
  value: T
  options: { value: T; label: string }[]
  onChange: (value: T) => void
  className?: string
}) {
  const listRef = useRef<HTMLDivElement>(null)
  const itemRefs = useRef<Record<string, HTMLButtonElement | null>>({})
  const [thumb, setThumb] = useState<{ left: number; width: number; ready: boolean; animate: boolean }>({
    left: 0,
    width: 0,
    ready: false,
    animate: false,
  })

  useLayoutEffect(() => {
    const update = () => {
      const el = itemRefs.current[value]
      if (!el) return
      setThumb((prev) => ({
        left: el.offsetLeft,
        width: el.offsetWidth,
        ready: true,
        animate: prev.ready,
      }))
    }
    update()
    const list = listRef.current
    if (!list) return
    const observer = new ResizeObserver(update)
    observer.observe(list)
    return () => observer.disconnect()
  }, [value])

  return (
    <div
      ref={listRef}
      role="tablist"
      aria-label={label}
      className={cn(
        "relative inline-flex h-8 items-center rounded-lg bg-foreground/[0.045] p-0.5 shadow-[inset_0_0_0_1px_rgb(0_0_0/0.05)] dark:bg-white/[0.04] dark:shadow-[inset_0_0_0_1px_rgb(255_255_255/0.06)]",
        className,
      )}
    >
      {thumb.ready && (
        <span
          aria-hidden
          className={cn(
            "pointer-events-none absolute top-0.5 bottom-0.5 left-0 rounded-[6px] bg-card shadow-[0_1px_2px_rgb(0_0_0/0.06),0_0_0_0.5px_rgb(0_0_0/0.08)] dark:bg-white/[0.11] dark:shadow-[inset_0_1px_0_rgb(255_255_255/0.09),0_1px_3px_rgb(0_0_0/0.4)]",
            thumb.animate && "transition-[transform,width] duration-250 ease-[cubic-bezier(0.23,1,0.32,1)]",
          )}
          style={{ width: thumb.width, transform: `translateX(${thumb.left}px)` }}
        />
      )}
      {options.map((opt) => {
        const active = opt.value === value
        return (
          <button
            key={opt.value}
            ref={(node) => {
              itemRefs.current[opt.value] = node
            }}
            type="button"
            role="tab"
            aria-selected={active}
            onClick={() => onChange(opt.value)}
            className={cn(
              "relative z-10 inline-flex h-7 flex-1 items-center justify-center rounded-[6px] px-2.5 text-[13px] font-medium whitespace-nowrap transition-[color,transform] duration-150 focus-visible:outline-2 focus-visible:outline-offset-3 focus-visible:outline-foreground active:scale-[0.97]",
              active ? "text-foreground" : "text-muted-foreground hover:text-foreground",
            )}
          >
            {opt.label}
          </button>
        )
      })}
    </div>
  )
}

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

  return (
    <header className="rise-in relative flex flex-wrap items-center justify-between gap-4">
      <div className="flex items-baseline gap-2.5">
        <h1 className="text-[15px] font-medium tracking-[-0.015em] text-balance text-foreground">
          {d.mine ? "Your usage" : "Usage"}
        </h1>
        <span className="text-muted-foreground/35" aria-hidden>
          /
        </span>
        <span className="text-[13px] text-muted-foreground tabular-nums">
          <Scritto value={d.period} />
        </span>
      </div>

      <div className="flex w-full flex-wrap items-center gap-2 md:w-auto">
        <Segmented
          label="Whose usage"
          className="max-md:flex-1"
          value={d.mine ? "me" : "all"}
          options={[
            { value: "all", label: "Everyone" },
            { value: "me", label: "Just me" },
          ]}
          onChange={(v) => go({ view: v === "me" ? "me" : undefined })}
        />
        <Segmented
          label="Period"
          className="max-md:flex-1"
          value={String(d.days)}
          options={d.ranges.map((r) => ({ value: String(r), label: `${r}d` }))}
          onChange={(v) => go({ days: Number(v) as DashboardSearch["days"] })}
        />
        <div className="ml-0.5 flex items-center gap-1.5 max-md:absolute max-md:top-0 max-md:right-0">
          <Tooltip>
            <TooltipTrigger
              render={
                <button
                  type="button"
                  aria-label="Refresh"
                  onClick={onRefresh}
                  className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-[background-color,color,transform] duration-150 hover:bg-foreground/[0.05] hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-3 focus-visible:outline-foreground active:scale-[0.96] dark:hover:bg-white/[0.06]"
                />
              }
            >
              <RefreshCwIcon className={cn("size-3.5", fetching && "animate-spin")} strokeWidth={1.75} />
            </TooltipTrigger>
            <TooltipContent>Refresh</TooltipContent>
          </Tooltip>
          <Tooltip>
            <TooltipTrigger
              render={
                <Avatar className="size-7 after:hidden">
                  {d.viewer.avatar && (
                    <AvatarImage
                      src={d.viewer.avatar}
                      alt=""
                      referrerPolicy="no-referrer"
                      className="outline outline-1 -outline-offset-1 outline-[oklch(0_0_0/0.1)] dark:outline-[oklch(1_0_0/0.1)]"
                    />
                  )}
                  <AvatarFallback className="bg-foreground/[0.06] text-[11px] font-medium text-foreground/80 dark:bg-white/[0.08]">
                    {d.viewer.initials}
                  </AvatarFallback>
                </Avatar>
              }
            />
            <TooltipContent>Signed in as {d.viewer.name}</TooltipContent>
          </Tooltip>
        </div>
      </div>
    </header>
  )
}
