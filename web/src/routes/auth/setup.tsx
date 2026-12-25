import { createFileRoute } from '@tanstack/react-router'

import { ConfirmLink } from '@/components/confirm-link'

export const Route = createFileRoute('/auth/setup')({
  component: () => (
    <ConfirmLink
      title="Welcome to Quiver"
      intro="Set up your account: you’ll add Quiver to your authenticator app (such as Bitwarden) and save recovery codes."
      action="Start setup"
    />
  ),
})
