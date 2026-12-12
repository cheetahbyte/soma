import { describe, expect, it } from "vitest"

import { dashboardSchema, dashboardSearch } from "./api"

describe("dashboardSearch", () => {
  it("accepts today", () => {
    expect(dashboardSearch.parse({ days: 1 }).days).toBe(1)
  })
  it("falls back to 30 days and everyone for unknown values", () => {
    expect(dashboardSearch.parse({ days: 5, view: "them" })).toEqual({ days: 30, view: undefined })
    expect(dashboardSearch.parse({ days: 7, view: "me" })).toEqual({ days: 7, view: "me" })
  })
})

describe("dashboardSchema", () => {
  it("rejects a reply the app can't draw", () => {
    expect(dashboardSchema.safeParse({ viewer: { name: "leo", initials: "L" } }).success).toBe(false)
  })
})
