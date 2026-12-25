import type { QueryClient } from '@tanstack/react-query'
import { createRootRouteWithContext, Link, Outlet } from '@tanstack/react-router'

export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: () => <Outlet />,
  notFoundComponent: NotFound,
})

function NotFound() {
  return (
    <main className="grid h-full place-items-center">
      <div className="text-center">
        <p className="text-lg font-medium">Nothing here yet</p>
        <Link to="/" className="mt-2 inline-block text-sm underline">
          Go to the start page
        </Link>
      </div>
    </main>
  )
}
