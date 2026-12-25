import { useMutation, useQuery } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'

import { signInStateQuery } from '@/api/auth'
import {
  approveGrant,
  denyGrant,
  findGrant,
  forgetGrantCode,
  type Grant,
  normalizeUserCode,
  pendingGrantCode,
  rememberGrantCode,
} from '@/api/machines'
import { useStepUp } from '@/components/step-up'
import { AuthCard, Button, ErrorMessage, Field, SecondaryButton } from '@/components/ui'

// Approving a machine grant (docs/04-api.md#machine-grants): `quiver import` on an enrolled machine asks for a
// short-lived token to upload that machine's skills and instructions to the library and move the machine to a new
// profile. The terminal shows a code and opens this page.

export const Route = createFileRoute('/auth/grant')({
  validateSearch: (search: Record<string, unknown>): { code?: string } => {
    const code = search.code
    return typeof code === 'string' && code.trim() ? { code: code.trim() } : {}
  },
  component: GrantPage,
})

const title = 'Allow an upload from a machine'

function GrantPage() {
  const search = Route.useSearch()
  // The code from the link (or one remembered across signing in), read once and kept in state; the address bar
  // drops it right away, as on the device page. A reload then asks for the code again.
  const [code, setCode] = useState<string | null>(() => {
    if (search.code) {
      window.history.replaceState(null, '', window.location.pathname)
      return normalizeUserCode(search.code)
    }
    return pendingGrantCode()
  })
  const state = useQuery(signInStateQuery)
  const stage = state.data?.stage
  useEffect(() => {
    if (!stage) return
    // Not signed in yet: keep the code until they are back; signed in: it's in our state now.
    if (stage !== 'active' && code) rememberGrantCode(code)
    if (stage === 'active') forgetGrantCode()
  }, [stage, code])

  if (state.isPending) {
    return (
      <AuthCard title={title}>
        <p className="text-neutral-500">Loading…</p>
      </AuthCard>
    )
  }
  if (stage !== 'active') {
    return (
      <AuthCard title={title}>
        <p>Sign in first. You’ll come back here to allow the upload.</p>
        <Link to="/auth/sign-in" className="inline-block underline">
          Sign in
        </Link>
      </AuthCard>
    )
  }
  if (code) return <Lookup userCode={code} onOtherCode={() => setCode(null)} />
  return <Entry onCode={setCode} />
}

function Entry({ onCode }: { onCode: (code: string) => void }) {
  return (
    <AuthCard title={title}>
      <p>Type the code the terminal shows.</p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          const value = new FormData(e.currentTarget).get('code')
          const normalized = normalizeUserCode(typeof value === 'string' ? value : '')
          if (normalized) onCode(normalized)
        }}
      >
        <Field
          name="code"
          label="Code shown by quiver import"
          placeholder="XXXX-XXXX"
          required
          autoFocus
          autoCapitalize="characters"
          autoComplete="off"
          spellCheck={false}
        />
        <Button type="submit">Continue</Button>
      </form>
    </AuthCard>
  )
}

/** Looks the code up once and shows the request. */
function Lookup({ userCode, onOtherCode }: { userCode: string; onOtherCode: () => void }) {
  const find = useMutation({ mutationFn: findGrant })
  const started = useRef<string | null>(null)
  const findOnce = find.mutate
  useEffect(() => {
    if (started.current === userCode) return
    started.current = userCode
    findOnce(userCode)
  }, [userCode, findOnce])

  if (find.isPending || find.isIdle) {
    return (
      <AuthCard title={title}>
        <p className="text-neutral-500">Looking up the request…</p>
      </AuthCard>
    )
  }
  if (find.isError || !find.data) {
    return (
      <AuthCard title={title}>
        <ErrorMessage error={find.error} />
        <button type="button" className="inline-block underline" onClick={onOtherCode}>
          Try another code
        </button>
      </AuthCard>
    )
  }
  return <Request grant={find.data} userCode={userCode} />
}

const isCancel = (err: unknown) => err instanceof Error && err.message === 'Cancelled.'

function Request({ grant, userCode }: { grant: Grant; userCode: string }) {
  const [decision, setDecision] = useState<'approved' | 'denied' | null>(null)
  const stepUp = useStepUp()
  const approve = useMutation({
    mutationFn: () => stepUp.run(() => approveGrant(userCode)),
    onSuccess: () => setDecision('approved'),
  })
  const deny = useMutation({
    mutationFn: () => denyGrant(userCode),
    onSuccess: () => setDecision('denied'),
  })

  if (decision === 'approved') {
    return (
      <AuthCard title={title}>
        <p>Allowed. The import in your terminal continues on its own within a few seconds.</p>
        <Link to="/machines" className="inline-block underline">
          Your machines
        </Link>
      </AuthCard>
    )
  }
  if (decision === 'denied') {
    return (
      <AuthCard title={title}>
        <p>Denied. Nothing was uploaded.</p>
        <Link to="/" className="inline-block underline">
          Back to Quiver
        </Link>
      </AuthCard>
    )
  }

  const name = grant.machine.label || grant.machine.hostname
  return (
    <AuthCard title={title}>
      <p className="text-center font-mono text-3xl font-semibold tracking-widest" aria-label="Code">
        {normalizeUserCode(userCode)}
      </p>
      <p role="note" className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-950 dark:text-amber-100">
        Only allow this if you ran <code>quiver import</code> on {name} yourself just now, and the code matches your
        terminal.
      </p>
      <p className="text-neutral-600 dark:text-neutral-400">
        For one hour, {name} may read your library and add new skills and instruction fragments to it. It may create
        the profile <strong>{grant.profile}</strong>, or, if an earlier import from {name} created it, use it again; set
        what that profile contains; and move itself to it. It may add a version only to a skill that no other profile
        uses. It can’t change or remove anything else: no other profile, no skill another profile uses, no fragment,
        and no other machine (machines you’ve put on <strong>{grant.profile}</strong> get what it sets). The import
        ends the access when it’s done.
      </p>
      <dl className="grid grid-cols-[7rem_1fr] gap-y-1.5">
        <dt className="text-neutral-500">Machine</dt>
        <dd className="font-medium">{name}</dd>
        <dt className="text-neutral-500">Hostname</dt>
        <dd>{grant.machine.hostname}</dd>
        <dt className="text-neutral-500">Platform</dt>
        <dd>{grant.machine.platform}</dd>
        <dt className="text-neutral-500">Profile</dt>
        <dd>{grant.profile}</dd>
        <dt className="text-neutral-500">Expires</dt>
        <dd>{new Date(grant.expires_at).toLocaleString()}</dd>
      </dl>

      {/* Cancelling the step-up dialog isn't an error to show. */}
      <ErrorMessage error={(isCancel(approve.error) ? null : approve.error) ?? deny.error} />

      <div className="flex gap-2">
        <Button disabled={approve.isPending || deny.isPending} onClick={() => approve.mutate()}>
          {approve.isPending ? 'Allowing…' : 'Allow'}
        </Button>
        <SecondaryButton
          className="w-full py-2"
          disabled={approve.isPending || deny.isPending}
          onClick={() => deny.mutate()}
        >
          {deny.isPending ? 'Denying…' : 'Deny'}
        </SecondaryButton>
      </div>
      {stepUp.dialog}
    </AuthCard>
  )
}
