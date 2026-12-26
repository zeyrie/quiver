import { createFileRoute, Outlet, redirect } from '@tanstack/react-router'

import { pathForStage, signInStateQuery } from '@/api/auth'
import { AppShell } from '@/components/app-shell'

// Every page under this layout needs a signed-in user. Others go to the page of the sign-in step they are at.
export const Route = createFileRoute('/_app')({
  beforeLoad: async ({ context }) => {
    const state = await context.queryClient.fetchQuery(signInStateQuery)
    if (state.stage !== 'active') throw redirect({ to: pathForStage(state.stage) })
  },
  component: () => (
    <AppShell>
      <Outlet />
    </AppShell>
  ),
})
