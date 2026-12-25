import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'

import { revokeSession, type SessionInfo, sessionsQuery } from '@/api/auth'
import { ErrorMessage, SecondaryButton } from '@/components/ui'

export const Route = createFileRoute('/_app/sessions')({
  component: Sessions,
})

function Sessions() {
  const sessions = useQuery(sessionsQuery)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const revoke = useMutation({
    mutationFn: (s: SessionInfo) => revokeSession(s.id),
    onSuccess: async (_, s) => {
      if (s.current) {
        queryClient.clear()
        await navigate({ to: '/auth/sign-in' })
        return
      }
      await queryClient.invalidateQueries({ queryKey: sessionsQuery.queryKey })
    },
  })
  return (
    <main className="mx-auto max-w-2xl p-8">
      <Link to="/" className="text-sm underline">
        ← Back
      </Link>
      <h1 className="mt-4 text-2xl font-semibold tracking-tight">Your sessions</h1>
      <p className="mt-1 text-sm text-neutral-500">Browsers where you are signed in. Revoke any you don’t recognise.</p>
      <ErrorMessage error={sessions.error ?? revoke.error} />
      <ul className="mt-6 divide-y divide-neutral-200 rounded-xl border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {sessions.data?.sessions.map((s) => (
          <li key={s.id} className="flex items-center justify-between gap-4 p-4 text-sm">
            <div className="min-w-0">
              <p className="truncate font-medium">
                {s.user_agent || 'Unknown browser'}
                {s.current && <span className="ml-2 rounded bg-green-100 px-1.5 py-0.5 text-xs text-green-800">This browser</span>}
              </p>
              <p className="text-neutral-500">
                {s.ip ? `${s.ip} · ` : ''}signed in {new Date(s.created_at).toLocaleString()} · last seen{' '}
                {new Date(s.last_seen_at).toLocaleString()}
              </p>
            </div>
            <SecondaryButton onClick={() => revoke.mutate(s)} disabled={revoke.isPending}>
              {s.current ? 'Sign out' : 'Revoke'}
            </SecondaryButton>
          </li>
        ))}
      </ul>
    </main>
  )
}
