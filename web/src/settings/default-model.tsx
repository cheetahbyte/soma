import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"

import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { surfaceCard } from "@/dashboard/summary"
import {
  type Preferences,
  levelsOf,
  modelsQuery,
  preferencesQuery,
  reasoningLevels,
  savePreferences,
  upstreamsQuery,
} from "@/lib/account"
import { cn } from "@/lib/utils"

export function DefaultModel() {
  const preferences = useQuery(preferencesQuery)
  const upstreams = useQuery(upstreamsQuery)
  const error = preferences.error ?? upstreams.error
  return (
    <section aria-labelledby="default-model" className={cn(surfaceCard, "p-5 sm:p-6")}>
      <h2 id="default-model" className="text-sm font-medium">
        Default model
      </h2>
      <p className="mt-1 text-[13px] text-pretty text-muted-foreground">
        Connected applications can read this and use it for new conversations.
      </p>
      {error ? (
        <p role="alert" className="mt-4 text-[13px] text-destructive">
          {error.message}
        </p>
      ) : preferences.data && upstreams.data ? (
        <Form saved={preferences.data} upstreams={upstreams.data} />
      ) : (
        <Skeleton className="mt-4 h-24 w-full" />
      )}
    </section>
  )
}

function Form({ saved, upstreams }: { saved: Preferences; upstreams: string[] }) {
  const [draft, setDraft] = useState(saved)
  const client = useQueryClient()
  const models = useQuery(modelsQuery(draft.upstream))
  const save = useMutation({
    mutationFn: savePreferences,
    onSuccess: (now) => client.setQueryData(preferencesQuery.queryKey, now),
  })
  const change = (next: Partial<Preferences>) => {
    save.reset()
    setDraft((d) => ({ ...d, ...next }))
  }
  const levels = levelsOf(models.data?.find((m) => m.id === draft.model))
  const changed =
    draft.upstream !== saved.upstream || draft.model !== saved.model || draft.reasoningEffort !== saved.reasoningEffort
  const incomplete = draft.upstream !== "" && draft.model === ""
  return (
    <form
      className="mt-4 flex flex-col gap-4"
      onSubmit={(e) => {
        e.preventDefault()
        save.mutate(draft)
      }}
    >
      <div className="grid gap-4 sm:grid-cols-3">
        <Choice
          label="Provider"
          empty="No preference"
          value={draft.upstream}
          options={upstreams}
          onChange={(upstream) => change({ upstream, model: "" })}
        />
        <Choice
          label="Model"
          empty={models.isFetching ? "Loading models" : draft.upstream ? "Choose a model" : "No preference"}
          value={draft.model}
          options={models.data?.map((m) => m.id) ?? []}
          disabled={draft.upstream === ""}
          onChange={(model) => {
            const supported = levelsOf(models.data?.find((m) => m.id === model))
            change({ model, reasoningEffort: supported.includes(draft.reasoningEffort) ? draft.reasoningEffort : "" })
          }}
        />
        <Choice
          label="Reasoning effort"
          empty="No preference"
          value={draft.reasoningEffort}
          options={reasoningLevels.filter((l) => levels.includes(l))}
          onChange={(reasoningEffort) => change({ reasoningEffort })}
        />
      </div>
      {models.error && (
        <p role="alert" className="text-[13px] text-destructive">
          Could not list the models: {models.error.message}
        </p>
      )}
      <div className="flex items-center gap-3">
        <Button type="submit" disabled={!changed || incomplete || save.isPending}>
          Save
        </Button>
        <p role="status" className={cn("text-[13px] text-muted-foreground", save.error && "text-destructive")}>
          {save.error ? save.error.message : save.isSuccess && "Saved"}
        </p>
      </div>
    </form>
  )
}

function Choice({
  label,
  empty,
  value,
  options,
  disabled,
  onChange,
}: {
  label: string
  empty: string
  value: string
  options: string[]
  disabled?: boolean
  onChange: (value: string) => void
}) {
  // A saved value stays visible when the server no longer lists it.
  const listed = value === "" || options.includes(value) ? options : [value, ...options]
  return (
    <label className="flex min-w-0 flex-col gap-1.5 text-[13px] text-muted-foreground">
      {label}
      <select
        className="h-9 w-full rounded-lg border border-input bg-background px-2.5 text-sm text-foreground outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:opacity-50"
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
      >
        <option value="">{empty}</option>
        {listed.map((o) => (
          <option key={o} value={o}>
            {o}
          </option>
        ))}
      </select>
    </label>
  )
}
