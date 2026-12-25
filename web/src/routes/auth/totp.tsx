import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'

import { verifyTOTP } from '@/api/auth'
import { afterSignInPath } from '@/api/machines'
import { CodeForm } from '@/components/code-form'
import { AuthCard, needsNewSignIn } from '@/components/ui'

export const Route = createFileRoute('/auth/totp')({
  component: TOTP,
})

function TOTP() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const verify = useMutation({
    mutationFn: verifyTOTP,
    onSuccess: async () => {
      await queryClient.invalidateQueries()
      await navigate({ to: afterSignInPath() })
    },
  })
  return (
    <AuthCard title="Enter your code">
      <p>Open your authenticator app and enter the 6-digit code for Quiver.</p>
      <CodeForm label="Code" action="Sign in" pending={verify.isPending} error={verify.error} onSubmit={verify.mutate} />
      {needsNewSignIn(verify.error) ? (
        <Link to="/auth/sign-in" className="inline-block underline">
          Start again
        </Link>
      ) : (
        <Link to="/auth/recovery" className="inline-block text-neutral-500 underline">
          Lost your authenticator? Use a recovery code
        </Link>
      )}
    </AuthCard>
  )
}
