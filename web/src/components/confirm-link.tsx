import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'

import { confirmLink, pathForStage, signInStateQuery, tokenFromHash } from '@/api/auth'
import { AuthCard, Button, ErrorMessage } from './ui'

/**
 * The page a sign-in, setup or login link opens. Opening it changes nothing: the link is used only when the person
 * presses the button, so mail scanners that open links can't use it up.
 */
export function ConfirmLink({ title, intro, action }: { title: string; intro: string; action: string }) {
  // Read once, then drop the token from the address bar and history.
  const [token] = useState(() => {
    const t = tokenFromHash(window.location.hash)
    if (t) window.history.replaceState(null, '', window.location.pathname)
    return t
  })
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const confirm = useMutation({
    mutationFn: () => confirmLink(token),
    onSuccess: async (state) => {
      queryClient.setQueryData(signInStateQuery.queryKey, state)
      await navigate({ to: pathForStage(state.stage) })
    },
  })
  if (!token) {
    return (
      <AuthCard title={title}>
        <p>This link is incomplete. Open the whole link from the email, or ask for a new one.</p>
        <Link to="/auth/sign-in" className="inline-block underline">
          Sign in
        </Link>
      </AuthCard>
    )
  }
  return (
    <AuthCard title={title}>
      <p>{intro}</p>
      <ErrorMessage error={confirm.error} />
      {confirm.isError && (
        <Link to="/auth/sign-in" className="inline-block underline">
          Ask for a new link
        </Link>
      )}
      <Button onClick={() => confirm.mutate()} disabled={confirm.isPending || confirm.isError}>
        {confirm.isPending ? 'Checking…' : action}
      </Button>
    </AuthCard>
  )
}
