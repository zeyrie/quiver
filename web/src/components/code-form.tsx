import { useState } from 'react'

import { Button, ErrorMessage, Field } from './ui'

/** A form for one code: TOTP, recovery or step-up. */
export function CodeForm({
  label,
  action,
  pending,
  error,
  onSubmit,
  recovery = false,
}: {
  label: string
  action: string
  pending: boolean
  error: unknown
  onSubmit: (code: string) => void
  recovery?: boolean
}) {
  const [code, setCode] = useState('')
  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit(code)
      }}
    >
      <Field
        label={label}
        required
        autoFocus
        autoComplete="one-time-code"
        inputMode={recovery ? 'text' : 'numeric'}
        placeholder={recovery ? 'xxxxx-xxxxx' : '123456'}
        value={code}
        onChange={(e) => setCode(e.target.value)}
      />
      <ErrorMessage error={error} />
      <Button type="submit" disabled={pending}>
        {pending ? 'Checking…' : action}
      </Button>
    </form>
  )
}
