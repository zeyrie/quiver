import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'

import { revokeSession, type SessionInfo, sessionsQuery } from '@/api/auth'
import { PageHeader } from '@/components/page'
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
    <div className="mx-auto max-w-4xl p-6 md:p-8">
      <PageHeader title="Your sessions" description="Browsers where you are signed in. Revoke any you don’t recognise." />
      <div className="mt-4">
        <ErrorMessage error={sessions.error ?? revoke.error} />
      </div>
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
    </div>
  )
}
