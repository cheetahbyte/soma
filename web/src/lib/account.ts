import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"

// The signed-in person's own account, served by pkg/server/account.go.
export const reasoningLevels = ["off", "minimal", "low", "medium", "high", "xhigh"]

const preferencesSchema = z.object({ upstream: z.string(), model: z.string(), reasoningEffort: z.string() })
export type Preferences = z.infer<typeof preferencesSchema>

const modelSchema = z.object({
  id: z.string(),
  thinking: z.array(z.string()).nullish(),
  reasoning: z.boolean().nullish(),
})
export type Model = z.infer<typeof modelSchema>

const applicationSchema = z.object({
  id: z.string(),
  client: z.string(),
  label: z.string().optional(),
  scope: z.string().optional(),
  created: z.string(),
  expiresAt: z.string().optional(),
  revokedAt: z.string().optional(),
  lastUsed: z.string().optional(),
})
export type Application = z.infer<typeof applicationSchema>

const errorSchema = z.object({ message: z.string() })

async function request(path: string, init?: RequestInit) {
  const res = await fetch(`/dashboard/api/${path}`, init)
  if (res.ok) return res
  const error = errorSchema.safeParse(await res.json().catch(() => null))
  // Only a missing session answers 401 without JSON; an upstream without a
  // login also answers 401, and signing in to Soma again wouldn't help.
  if (res.status === 401 && !error.success) {
    window.location.assign("/dashboard/settings")
    throw new Error("Not signed in")
  }
  throw new Error(error.success ? error.data.message : `The server answered ${res.status}`)
}

export const preferencesQuery = queryOptions({
  queryKey: ["preferences"],
  queryFn: async ({ signal }) => preferencesSchema.parse(await (await request("preferences", { signal })).json()),
})

export const upstreamsQuery = queryOptions({
  queryKey: ["upstreams"],
  queryFn: async ({ signal }) =>
    z.object({ upstreams: z.array(z.string()) }).parse(await (await request("upstreams", { signal })).json()).upstreams,
})

export const modelsQuery = (upstream: string) =>
  queryOptions({
    queryKey: ["models", upstream],
    enabled: upstream !== "",
    retry: false,
    queryFn: async ({ signal }) => {
      const res = await request(`info?${new URLSearchParams({ upstream })}`, { signal })
      return z.object({ models: z.array(modelSchema) }).parse(await res.json()).models
    },
  })

export const applicationsQuery = queryOptions({
  queryKey: ["applications"],
  queryFn: async ({ signal }) => {
    const res = await request("tokens", { signal })
    const { tokens } = z.object({ tokens: z.array(applicationSchema) }).parse(await res.json())
    return connected(tokens, Date.now())
  },
})

/** Applications that still have access, most recently active first. */
export function connected(tokens: Application[], now: number) {
  const activity = (t: Application) => Date.parse(t.lastUsed ?? t.created)
  return tokens
    .filter((t) => !t.revokedAt && (!t.expiresAt || Date.parse(t.expiresAt) > now))
    .toSorted((a, b) => activity(b) - activity(a))
}

export async function savePreferences(preferences: Preferences) {
  await request("preferences", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(preferences),
  })
  return preferences
}

export async function revokeApplication(id: string) {
  await request(`tokens/${encodeURIComponent(id)}`, { method: "DELETE" })
}

/** The reasoning levels a model supports, as config.ModelInfo.Levels does. */
export function levelsOf(model: Model | undefined) {
  if (model?.reasoning === false) return ["off"]
  return model?.thinking?.length ? model.thinking : reasoningLevels
}
