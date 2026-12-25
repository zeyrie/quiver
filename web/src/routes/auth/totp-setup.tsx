import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'

import { beginTOTPSetup, confirmTOTPSetup } from '@/api/auth'
import { afterSignInPath } from '@/api/machines'
import { CodeForm } from '@/components/code-form'
import { AuthCard, Button, ErrorMessage, needsNewSignIn } from '@/components/ui'

export const Route = createFileRoute('/auth/totp-setup')({
  component: TOTPSetup,
})

function TOTPSetup() {
  // A query, not a mutation, so React's double effects in development don't make two secrets: concurrent fetches of
  // one key share a request. Every new secret replaces the last, so it's never refetched behind the person's back.
  const enrollment = useQuery({
    queryKey: ['totp-setup'],
    queryFn: beginTOTPSetup,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const confirm = useMutation({ mutationFn: confirmTOTPSetup })
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  if (confirm.data) {
    return (
      <AuthCard title="Save your recovery codes">
        <p>
          If you lose your authenticator, each of these codes signs you in once. Save them in your password manager now:
          they won’t be shown again.
        </p>
        <ul className="grid grid-cols-2 gap-2 rounded-md bg-neutral-100 p-3 font-mono dark:bg-neutral-800">
          {confirm.data.recovery_codes.map((c) => (
            <li key={c}>{c}</li>
          ))}
        </ul>
        <Button
          onClick={async () => {
            await queryClient.invalidateQueries()
            await navigate({ to: afterSignInPath() })
          }}
        >
          I’ve saved them, continue
        </Button>
      </AuthCard>
    )
  }

  return (
    <AuthCard title="Set up your authenticator">
      {enrollment.isPending && <p className="text-neutral-500">Preparing…</p>}
      <ErrorMessage error={enrollment.error} />
      {needsNewSignIn(enrollment.error) && (
        <Link to="/auth/sign-in" className="inline-block underline">
          Start again
        </Link>
      )}
      {enrollment.data && (
        <>
          <p>Scan this QR code with your authenticator app (such as Bitwarden), or add the key by hand.</p>
          <img
            src={enrollment.data.qr_code}
            alt="QR code for your authenticator app"
            width={192}
            height={192}
            className="mx-auto rounded bg-white p-2"
          />
          <details className="text-neutral-500">
            <summary className="cursor-pointer">Can’t scan it?</summary>
            <p className="mt-2">Key:</p>
            <code className="block rounded bg-neutral-100 p-2 break-all dark:bg-neutral-800">{enrollment.data.secret}</code>
            <p className="mt-2">Or the whole URI:</p>
            <code className="block rounded bg-neutral-100 p-2 text-xs break-all dark:bg-neutral-800">
              {enrollment.data.otpauth_uri}
            </code>
          </details>
          <CodeForm
            label="Enter the code it shows"
            action="Confirm"
            pending={confirm.isPending}
            error={confirm.error}
            onSubmit={confirm.mutate}
          />
        </>
      )}
    </AuthCard>
  )
}
