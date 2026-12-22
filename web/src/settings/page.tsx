import { Link } from "@tanstack/react-router"
import { ArrowLeft } from "lucide-react"

import { buttonVariants } from "@/components/ui/button"
import { Applications } from "./applications"
import { DefaultModel } from "./default-model"

export function SettingsPage() {
  return (
    <div className="min-h-screen bg-background">
      <main className="mx-auto flex max-w-3xl flex-col gap-5 px-4 pb-12 md:px-8">
        <header className="flex items-center gap-2 pt-6 sm:pt-8">
          <Link
            to="/"
            search={{ days: 30 }}
            aria-label="Back to usage"
            title="Back to usage"
            className={buttonVariants({ variant: "ghost", size: "icon" })}
          >
            <ArrowLeft className="text-muted-foreground" />
          </Link>
          <h1 className="text-lg font-semibold tracking-tight">Account settings</h1>
        </header>
        <DefaultModel />
        <Applications />
      </main>
    </div>
  )
}
