import { useMutation } from '@tanstack/react-query'
import { createFileRoute, redirect, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'

import { requestMagicLink, signInStateQuery } from '@/api/auth'
import { AuthCard, Button, ErrorMessage, Field } from '@/components/ui'

export const Route = createFileRoute('/auth/sign-in')({
  beforeLoad: async ({ context }) => {
    const state = await context.queryClient.fetchQuery(signInStateQuery).catch(() => null)
    if (state?.stage === 'active') throw redirect({ to: '/' })
  },
  component: SignIn,
})

function SignIn() {
  const [email, setEmail] = useState('')
  const navigate = useNavigate()
  const request = useMutation({
    mutationFn: requestMagicLink,
    onSuccess: () => navigate({ to: '/auth/check-email', search: { email } }),
  })
  return (
    <AuthCard title="Sign in">
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          request.mutate(email)
        }}
      >
        <Field
          label="Email address"
          type="email"
          autoComplete="email"
          required
          autoFocus
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />
        <ErrorMessage error={request.error} />
        <Button type="submit" disabled={request.isPending}>
          {request.isPending ? 'Sending…' : 'Email me a sign-in link'}
        </Button>
      </form>
    </AuthCard>
  )
}
