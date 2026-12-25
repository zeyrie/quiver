import { createFileRoute, Link } from '@tanstack/react-router'

import { AuthCard } from '@/components/ui'

export const Route = createFileRoute('/auth/check-email')({
  validateSearch: (search: Record<string, unknown>): { email?: string } => ({
    email: typeof search.email === 'string' ? search.email : undefined,
  }),
  component: CheckEmail,
})

function CheckEmail() {
  const { email } = Route.useSearch()
  return (
    <AuthCard title="Check your email">
      <p>
        If {email ? <strong>{email}</strong> : 'that address'} has an account, a sign-in link is on its way. It works once,
        for 15 minutes.
      </p>
      <p className="text-neutral-500">You’ll also need a code from your authenticator app.</p>
      <Link to="/auth/sign-in" className="inline-block underline">
        Use another address
      </Link>
    </AuthCard>
  )
}
