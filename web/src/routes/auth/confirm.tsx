import { createFileRoute } from '@tanstack/react-router'

import { ConfirmLink } from '@/components/confirm-link'

export const Route = createFileRoute('/auth/confirm')({
  component: () => (
    <ConfirmLink
      title="Sign in"
      intro="Press the button to continue signing in. Next you’ll enter a code from your authenticator app."
      action="Continue signing in"
    />
  ),
})
