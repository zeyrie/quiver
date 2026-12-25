import { useCallback, useRef, useState, type ReactNode } from 'react'

import { stepUp } from '@/api/auth'
import { ApiError } from '@/api/client'
import { CodeForm } from './code-form'
import { SecondaryButton } from './ui'

interface Pending {
  readonly action: () => Promise<unknown>
  readonly resolve: (value: unknown) => void
  readonly reject: (reason: Error) => void
}

const asError = (err: unknown) => (err instanceof Error ? err : new Error(String(err)))

/** Whether err is the step-up dialog being cancelled: not an error to show. */
export function isCancelled(err: unknown): boolean {
  return err instanceof Error && err.message === 'Cancelled.'
}

/**
 * Runs a sensitive action, asking for a fresh TOTP code first when the server answers 403 step_up_required.
 * Put `dialog` in the caller's JSX. `run` resolves or rejects with the action's own result.
 */
export function useStepUp(): { run: <T>(action: () => Promise<T>) => Promise<T>; dialog: ReactNode } {
  const pending = useRef<Pending | null>(null)
  const [open, setOpen] = useState(false)
  const [verifying, setVerifying] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const run = useCallback(<T,>(action: () => Promise<T>): Promise<T> => {
    return new Promise<T>((resolve, reject) => {
      action().then(resolve, (err: unknown) => {
        if (!(err instanceof ApiError) || err.code !== 'step_up_required') {
          reject(asError(err))
          return
        }
        // A second request replaces any dialog still waiting for a code.
        pending.current?.reject(new Error('Cancelled.'))
        pending.current = { action, resolve: resolve as (value: unknown) => void, reject }
        setError(null)
        setVerifying(false)
        setOpen(true)
      })
    })
  }, [])

  const cancel = () => {
    const p = pending.current
    pending.current = null
    setOpen(false)
    setError(null)
    setVerifying(false)
    p?.reject(new Error('Cancelled.'))
  }

  const submit = async (code: string) => {
    const p = pending.current
    if (!p) return
    setVerifying(true)
    setError(null)
    try {
      await stepUp(code)
    } catch (err) {
      setVerifying(false)
      setError(err)
      return
    }
    pending.current = null
    setOpen(false)
    setVerifying(false)
    // The action is retried once; its answer (or error) decides the caller's promise.
    try {
      p.resolve(await p.action())
    } catch (err) {
      p.reject(asError(err))
    }
  }

  const dialog = open ? (
    <div className="fixed inset-0 z-50 grid place-items-center bg-black/40 p-6" role="dialog" aria-modal="true">
      <div className="w-full max-w-sm rounded-xl border border-neutral-200 bg-white p-6 shadow-sm dark:border-neutral-800 dark:bg-neutral-900">
        <p className="text-xs font-semibold tracking-widest text-neutral-400 uppercase">Quiver</p>
        <h2 className="mt-1 text-xl font-semibold tracking-tight">Confirm it’s you</h2>
        <div className="mt-4 space-y-4 text-sm">
          <p>This action needs a fresh code from your authenticator app.</p>
          <CodeForm
            label="Code from your authenticator app"
            action="Confirm"
            pending={verifying}
            error={error}
            onSubmit={submit}
          />
          <SecondaryButton type="button" onClick={cancel} disabled={verifying}>
            Cancel
          </SecondaryButton>
        </div>
      </div>
    </div>
  ) : null

  return { run, dialog }
}
