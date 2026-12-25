import { useQuery } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'

import { meQuery } from '@/api/auth'
import { metaQuery, versionLabel } from '@/api/meta'
import { ErrorMessage } from '@/components/ui'
import { SignOutButton } from '@/components/sign-out'

export const Route = createFileRoute('/_app/')({
  component: Home,
})

function Home() {
  const me = useQuery(meQuery)
  const meta = useQuery(metaQuery)
  return (
    <main className="mx-auto max-w-2xl p-8">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Quiver</h1>
        <SignOutButton />
      </header>
      <section className="mt-8 rounded-xl border border-neutral-200 p-6 dark:border-neutral-800">
        {me.isPending && <p className="text-sm text-neutral-500">Loading…</p>}
        <ErrorMessage error={me.error} />
        {me.data && (
          <dl className="grid grid-cols-[8rem_1fr] gap-y-2 text-sm">
            <dt className="text-neutral-500">Signed in as</dt>
            <dd className="font-medium">{me.data.display_name || me.data.username}</dd>
            <dt className="text-neutral-500">Email</dt>
            <dd>{me.data.email}</dd>
            <dt className="text-neutral-500">Role</dt>
            <dd>{me.data.role === 'owner' ? 'Owner (server admin)' : 'Member'}</dd>
          </dl>
        )}
        <div className="mt-6 flex gap-4 text-sm">
          <Link to="/machines" className="underline">
            Machines
          </Link>
          <Link to="/auth/device" className="underline">
            Approve a machine
          </Link>
          <Link to="/sessions" className="underline">
            Your sessions
          </Link>
        </div>
      </section>
      <p className="mt-8 text-xs text-neutral-400">{meta.data && `Server ${versionLabel(meta.data)}`}</p>
    </main>
  )
}
