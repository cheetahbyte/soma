import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"

// The JSON of GET /dashboard/api, built by server/dashboard.go. Numbers
// arrive formatted; the chart also gets the raw values.
const tile = z.object({
  label: z.string(),
  value: z.string(),
  delta: z.string(),
  tone: z.enum(["good", "bad", ""]),
})

const day = z.object({
  date: z.string(),
  label: z.string(),
  total: z.string(),
  values: z.record(z.string(), z.number()),
  shown: z.record(z.string(), z.string()),
})

export const dashboardSchema = z.object({
  viewer: z.object({ name: z.string(), avatar: z.string().optional(), initials: z.string() }),
  mine: z.boolean(),
  days: z.number(),
  ranges: z.array(z.number()),
  period: z.string(),
  tiles: z.array(tile).length(5),
  metric: z.enum(["cost", "tokens"]),
  chart: z
    .object({
      top: z.number(),
      ticks: z.array(z.object({ value: z.number(), label: z.string() })),
      days: z.array(day),
    })
    .nullable(),
  people: z.array(
    z.object({
      name: z.string(),
      color: z.string(),
      requests: z.string(),
      tokens: z.string(),
      cost: z.string(),
      lastActive: z.string(),
      share: z.number(),
    }),
  ),
  models: z.array(
    z.object({
      upstream: z.string(),
      model: z.string(),
      requests: z.string(),
      tokens: z.string(),
      cost: z.string(),
      cacheHit: z.string(),
      ttft50: z.string(),
      ttft95: z.string(),
      failRate: z.string(),
      alarm: z.boolean(),
    }),
  ),
  notes: z.array(z.string()),
})

export type Dashboard = z.infer<typeof dashboardSchema>
export type Day = z.infer<typeof day>

export const dashboardSearch = z.object({
  days: z.union([z.literal(1), z.literal(7), z.literal(30), z.literal(90)]).catch(30),
  view: z.enum(["me"]).optional().catch(undefined),
})

export type DashboardSearch = z.infer<typeof dashboardSearch>

export const dashboardQuery = ({ days, view }: DashboardSearch) =>
  queryOptions({
    queryKey: ["dashboard", days, view ?? "all"],
    queryFn: async ({ signal }) => {
      const params = new URLSearchParams({ days: String(days) })
      if (view) params.set("view", view)
      const res = await fetch(`/dashboard/api?${params}`, { signal })
      if (res.status === 401) {
        // The page itself redirects to sign-in.
        window.location.assign("/dashboard")
        throw new Error("Not signed in")
      }
      if (!res.ok) throw new Error(`The server answered ${res.status}`)
      return dashboardSchema.parse(await res.json())
    },
  })
