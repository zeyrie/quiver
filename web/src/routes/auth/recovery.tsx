import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'

import { signInStateQuery, useRecoveryCode } from '@/api/auth'
import { CodeForm } from '@/components/code-form'
import { AuthCard } from '@/components/ui'

export const Route = createFileRoute('/auth/recovery')({
  component: Recovery,
})

function Recovery() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const use = useMutation({
    mutationFn: useRecoveryCode,
    onSuccess: async (state) => {
      queryClient.setQueryData(signInStateQuery.queryKey, state)
      await navigate({ to: '/auth/totp-setup' })
    },
  })
  return (
    <AuthCard title="Use a recovery code">
      <p>Enter one of the recovery codes you saved. Each works once. You’ll set up your authenticator again next.</p>
      <CodeForm
        label="Recovery code"
        action="Continue"
        recovery
        pending={use.isPending}
        error={use.error}
        onSubmit={use.mutate}
      />
      <Link to="/auth/totp" className="inline-block text-neutral-500 underline">
        Back to the authenticator code
      </Link>
    </AuthCard>
  )
}
