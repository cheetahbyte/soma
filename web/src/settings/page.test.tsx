// @vitest-environment happy-dom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { Applications } from "./applications"
import { DefaultModel } from "./default-model"

// An in-memory account behind the paths pkg/server/account.go serves.
let account: {
  preferences: { upstream: string; model: string; reasoningEffort: string }
  tokens: Record<string, string>[]
}

const json = (body: unknown, status = 200) => Response.json(body, { status })

function serve(input: string, init?: RequestInit): Response {
  const url = new URL(input, "http://soma.test")
  const route = `${init?.method ?? "GET"} ${url.pathname.replace("/dashboard/api/", "")}`
  if (route === "GET preferences") return json(account.preferences)
  if (route === "PUT preferences") {
    account.preferences = JSON.parse(String(init?.body))
    return json(account.preferences)
  }
  if (route === "GET upstreams") return json({ upstreams: ["chatgpt", "claude"] })
  if (route === "GET info") {
    if (url.searchParams.get("upstream") === "claude") {
      return json({ provider: true, kind: "auth", message: "claude has no login" }, 401)
    }
    return json({
      models: [
        { id: "fast", thinking: ["low", "high"], reasoning: null },
        { id: "plain", thinking: null, reasoning: false },
      ],
    })
  }
  if (route === "GET tokens") return json({ tokens: account.tokens })
  if (route.startsWith("DELETE tokens/")) {
    account.tokens = account.tokens.filter((t) => route !== `DELETE tokens/${t.id}`)
    return new Response(null, { status: 204 })
  }
  return new Response("not found", { status: 404 })
}

const show = (ui: React.ReactNode) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      {ui}
    </QueryClientProvider>,
  )

const options = (name: string) =>
  within(screen.getByLabelText(name))
    .getAllByRole("option")
    .map((o) => o.textContent)

beforeEach(() => {
  account = { preferences: { upstream: "", model: "", reasoningEffort: "" }, tokens: [] }
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => serve(input, init))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe("default model", () => {
  it("saves a provider, model and an effort the model supports", async () => {
    show(<DefaultModel />)
    fireEvent.change(await screen.findByLabelText("Provider"), { target: { value: "chatgpt" } })
    const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save" })
    expect(save.disabled).toBe(true) // a provider alone is not a default
    await screen.findByRole("option", { name: "fast" })
    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "fast" } })
    expect(options("Reasoning effort")).toEqual(["No preference", "low", "high"])
    fireEvent.change(screen.getByLabelText("Reasoning effort"), { target: { value: "high" } })
    fireEvent.click(save)
    await screen.findByText("Saved")
    expect(account.preferences).toEqual({ upstream: "chatgpt", model: "fast", reasoningEffort: "high" })
  })

  it("drops an effort the newly chosen model doesn't support", async () => {
    account.preferences = { upstream: "chatgpt", model: "fast", reasoningEffort: "high" }
    show(<DefaultModel />)
    await screen.findByRole("option", { name: "plain" })
    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "plain" } })
    fireEvent.click(screen.getByRole("button", { name: "Save" }))
    await screen.findByText("Saved")
    expect(account.preferences).toEqual({ upstream: "chatgpt", model: "plain", reasoningEffort: "" })
  })

  it("keeps the saved model and explains when its provider has no login", async () => {
    account.preferences = { upstream: "claude", model: "opus", reasoningEffort: "" }
    show(<DefaultModel />)
    expect((await screen.findByRole("alert")).textContent).toContain("claude has no login")
    expect(screen.getByLabelText<HTMLSelectElement>("Model").value).toBe("opus")
  })
})

describe("connected applications", () => {
  const created = "2026-12-01T10:00:00Z"

  it("lists only applications that still have access, with their activity and scope", async () => {
    account.tokens = [
      { id: "tok_1", client: "axon", created },
      {
        id: "tok_2",
        client: "callosum",
        label: "laptop",
        scope: "inference",
        created,
        lastUsed: "2026-12-20T10:00:00Z",
      },
      { id: "tok_3", client: "callosum", label: "lost", created, revokedAt: created },
      { id: "tok_4", client: "worker", label: "old", created, expiresAt: created },
    ]
    show(<Applications />)
    const rows = (await screen.findAllByRole("listitem")).map((r) => r.textContent)
    expect(rows).toHaveLength(2)
    expect(rows[0]).toMatch(/^laptopcallosum · Inference only · .*Last active /)
    expect(rows[1]).toMatch(/^axonFull access · .*No activity recorded/)
  })

  it("revokes one device only after confirmation", async () => {
    account.tokens = [
      { id: "tok_1", client: "callosum", label: "laptop", created },
      { id: "tok_2", client: "callosum", label: "server", created },
    ]
    show(<Applications />)
    fireEvent.click(await screen.findByRole("button", { name: "Revoke laptop" }))
    expect(account.tokens).toHaveLength(2)
    fireEvent.click(screen.getByRole("button", { name: "Confirm revoking laptop" }))
    await waitFor(() => expect(screen.queryByText("laptop")).toBeNull())
    expect(screen.getByText("server")).toBeTruthy()
    expect(account.tokens.map((t) => t.id)).toEqual(["tok_2"])
  })
})
