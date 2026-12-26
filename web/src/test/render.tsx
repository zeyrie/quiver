import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createBrowserHistory, createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { render } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'

import { routeTree } from '@/routeTree.gen'

export interface RenderAppOptions {
  /**
   * 'memory' (the default) renders with an in-memory history, which never listens to window's beforeunload. Use
   * 'browser' to exercise real unload blocking (the history is the browser one over jsdom's window).
   */
  history?: 'memory' | 'browser'
}

/**
 * Renders the whole console at a path: the real router and query client, against the fetch stub, inside
 * <StrictMode> like main.tsx, so effects run twice the way they do in the app.
 */
export function renderApp(path: string, options: RenderAppOptions = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  let history
  if (options.history === 'browser') {
    window.history.replaceState(null, '', path)
    history = createBrowserHistory({ window })
  } else {
    history = createMemoryHistory({ initialEntries: [path] })
  }
  const router = createRouter({ routeTree, context: { queryClient }, history })
  const result = render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </StrictMode>,
  )
  return { router, queryClient, user: userEvent.setup(), ...result }
}

/**
 * Dispatches a cancelable beforeunload event on window and reports whether it was cancelled (which is what
 * makes the browser ask "Leave site?"). Only meaningful with `renderApp(path, { history: 'browser' })`.
 */
export function beforeUnloadBlocked(): boolean {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}
