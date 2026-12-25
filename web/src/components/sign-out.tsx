import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'

import { signOut } from '@/api/auth'
import { SecondaryButton } from './ui'

export function SignOutButton() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const mutation = useMutation({
    mutationFn: signOut,
    onSettled: async () => {
      queryClient.clear()
      await navigate({ to: '/auth/sign-in' })
    },
  })
  return (
    <SecondaryButton onClick={() => mutation.mutate()} disabled={mutation.isPending}>
      Sign out
    </SecondaryButton>
  )
}
