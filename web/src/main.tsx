import { StrictMode, Suspense, lazy } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"

import "./index.css"
import { TooltipProvider } from "@/components/ui/tooltip"
import { dashboardSearch } from "@/lib/api"
import { DashboardPage } from "@/dashboard/page"
import { SettingsPage } from "@/settings/page"

const queryClient = new QueryClient({
  defaultOptions: { queries: { staleTime: 30_000, refetchOnWindowFocus: false } },
})

const rootRoute = createRootRoute()
const dashboardRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  validateSearch: dashboardSearch,
  component: DashboardPage,
})

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/settings",
  component: SettingsPage,
})

export const router = createRouter({
  routeTree: rootRoute.addChildren([dashboardRoute, settingsRoute]),
  basepath: "/dashboard",
})

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router
  }
}

// The annotation toolbar from agentation.com, only in development; the
// production build leaves it out.
const Annotations = import.meta.env.DEV
  ? lazy(() => import("agentation").then((m) => ({ default: m.Agentation })))
  : null

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>
    {Annotations && (
      <Suspense>
        <Annotations endpoint="http://localhost:4747" />
      </Suspense>
    )}
  </StrictMode>,
)
