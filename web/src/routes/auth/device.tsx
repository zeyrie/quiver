import { useMutation, useQuery } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'

import { signInStateQuery } from '@/api/auth'
import {
  approveEnrollment,
  claimEnrollment,
  denyEnrollment,
  type Enrollment,
  forgetDeviceCode,
  normalizeUserCode,
  pendingDeviceCode,
  rememberDeviceCode,
} from '@/api/machines'
import { type Profile, profilesQuery } from '@/api/profiles'
import { isCancelled, useStepUp } from '@/components/step-up'
import { AuthCard, Button, ErrorMessage, Field, SecondaryButton } from '@/components/ui'

export const Route = createFileRoute('/auth/device')({
  validateSearch: (search: Record<string, unknown>): { code?: string } => {
    const code = search.code
    return typeof code === 'string' && code.trim() ? { code: code.trim() } : {}
  },
  component: Device,
})

function Device() {
  const search = Route.useSearch()
  // The code from the link (or one remembered across signing in), read once and kept in state; the address bar
  // drops it right away, as the sign-in link page does with its token. A reload then asks for the code again.
  const [code, setCode] = useState<string | null>(() => {
    if (search.code) {
      window.history.replaceState(null, '', window.location.pathname)
      return normalizeUserCode(search.code)
    }
    return pendingDeviceCode()
  })
  const state = useQuery(signInStateQuery)
  const stage = state.data?.stage
  useEffect(() => {
    if (!stage) return
    // Not signed in yet: keep the code until they are back; signed in: it's in our state now.
    if (stage !== 'active' && code) rememberDeviceCode(code)
    if (stage === 'active') forgetDeviceCode()
  }, [stage, code])

  if (state.isPending) {
    return (
      <AuthCard title="Approve a machine">
        <p className="text-neutral-500">Loading…</p>
      </AuthCard>
    )
  }
  if (stage !== 'active') {
    return (
      <AuthCard title="Approve a machine">
        <p>Sign in first. You’ll come back here to approve the machine.</p>
        <Link to="/auth/sign-in" className="inline-block underline">
          Sign in
        </Link>
      </AuthCard>
    )
  }
  if (code) return <Approval userCode={code} onOtherCode={() => setCode(null)} />
  return <Entry onCode={setCode} />
}

/** Without a code in the link: type the one the terminal shows. Our field shows it as KXQM-BTRD. */
function Entry({ onCode }: { onCode: (code: string) => void }) {
  return (
    <AuthCard title="Approve a machine">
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
          label="Code shown by quiver enroll"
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

/** Claims the code once and shows the request to approve or deny. */
function Approval({ userCode, onOtherCode }: { userCode: string; onOtherCode: () => void }) {
  const claim = useMutation({ mutationFn: claimEnrollment })
  const started = useRef<string | null>(null)
  const claimOnce = claim.mutate
  useEffect(() => {
    if (started.current === userCode) return
    started.current = userCode
    claimOnce(userCode)
  }, [userCode, claimOnce])

  if (claim.isPending || claim.isIdle) {
    return (
      <AuthCard title="Approve a machine">
        <p className="text-neutral-500">Looking up the request…</p>
      </AuthCard>
    )
  }
  if (claim.isError || !claim.data) {
    return (
      <AuthCard title="Approve a machine">
        <ErrorMessage error={claim.error} />
        <button type="button" className="inline-block underline" onClick={onOtherCode}>
          Try another code
        </button>
      </AuthCard>
    )
  }
  return <Request enrollment={claim.data} userCode={userCode} />
}


function Request({ enrollment, userCode }: { enrollment: Enrollment; userCode: string }) {
  const profiles = useQuery(profilesQuery)
  const list = profiles.data ?? []
  const requestedIsYours = list.some((p) => p.slug === enrollment.requested_profile)
  const [profile, setProfile] = useState('')
  // Once the profiles are loaded, preselect the one the terminal suggested if it is one of yours.
  const preselected = useRef(false)
  useEffect(() => {
    if (preselected.current || !profiles.isSuccess) return
    preselected.current = true
    if (requestedIsYours) setProfile(enrollment.requested_profile)
  }, [profiles.isSuccess, requestedIsYours, enrollment.requested_profile])
  const [label, setLabel] = useState(enrollment.requested_label || enrollment.hostname)
  const [decision, setDecision] = useState<'approved' | 'denied' | null>(null)
  const stepUp = useStepUp()

  const approve = useMutation({
    mutationFn: () => stepUp.run(() => approveEnrollment(enrollment.id, profile, label.trim() || undefined)),
    onSuccess: () => setDecision('approved'),
  })
  const deny = useMutation({
    mutationFn: () => denyEnrollment(enrollment.id),
    onSuccess: () => setDecision('denied'),
  })

  if (decision === 'approved') {
    return (
      <AuthCard title="Approve a machine">
        <p>Approved. The machine finishes enrolling on its own within a few seconds.</p>
        <Link to="/machines" className="inline-block underline">
          Your machines
        </Link>
      </AuthCard>
    )
  }
  if (decision === 'denied') {
    return (
      <AuthCard title="Approve a machine">
        <p>Denied.</p>
        <Link to="/" className="inline-block underline">
          Back to Quiver
        </Link>
      </AuthCard>
    )
  }

  const noProfiles = profiles.isSuccess && list.length === 0
  const expired = enrollment.status === 'expired'
  const decided = enrollment.status !== 'pending'

  return (
    <AuthCard title="Approve a machine">
      <p className="text-center font-mono text-3xl font-semibold tracking-widest" aria-label="Code">
        {normalizeUserCode(userCode)}
      </p>
      <p role="note" className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-950 dark:text-amber-100">
        Only approve if you ran <code>quiver enroll</code> yourself just now, and the code matches your terminal.
      </p>
      <p className="text-neutral-600 dark:text-neutral-400">
        Check that the hostname and IP are the machine you expect.
      </p>
      <dl className="grid grid-cols-[7rem_1fr] gap-y-1.5">
        <dt className="text-neutral-500">Hostname</dt>
        <dd className="font-medium">{enrollment.hostname}</dd>
        <dt className="text-neutral-500">Platform</dt>
        <dd>{enrollment.platform}</dd>
        <dt className="text-neutral-500">IP</dt>
        <dd>{enrollment.ip ?? 'unknown'}</dd>
        <dt className="text-neutral-500">Label</dt>
        <dd>{enrollment.requested_label || '—'}</dd>
        <dt className="text-neutral-500">Profile</dt>
        <dd>{enrollment.requested_profile || '—'}</dd>
        <dt className="text-neutral-500">Key</dt>
        <dd className="break-all font-mono">{enrollment.fingerprint}</dd>
        <dt className="text-neutral-500">Expires</dt>
        <dd>{new Date(enrollment.expires_at).toLocaleString()}</dd>
      </dl>

      {/* Cancelling the step-up dialog isn't an error to show. */}
      <ErrorMessage error={profiles.error ?? (isCancelled(approve.error) ? null : approve.error) ?? deny.error} />

      {decided && (
        <p role="alert" className="rounded-md bg-neutral-100 px-3 py-2 dark:bg-neutral-800">
          {expired
            ? 'This request has expired. Run quiver enroll again for a new code.'
            : 'This request has already been decided.'}
        </p>
      )}

      {!decided && noProfiles && (
        <p>
          You have no profiles yet.{' '}
          <Link to="/profiles" target="_blank" rel="noopener noreferrer" className="underline">
            Create a profile
          </Link>{' '}
          (opens in a new tab), then come back to this tab to approve this machine.
        </p>
      )}

      {!decided && !noProfiles && (
        <>
          <label className="block">
            <span className="mb-1 block text-neutral-600 dark:text-neutral-400">Profile</span>
            <select
              className="w-full rounded-md border border-neutral-300 bg-transparent px-3 py-2 outline-none focus:border-neutral-900 dark:border-neutral-700 dark:focus:border-neutral-100"
              value={profile}
              disabled={!profiles.isSuccess}
              onChange={(e) => setProfile(e.target.value)}
            >
              <option value="">Choose a profile</option>
              {list.map((p: Profile) => (
                <option key={p.slug} value={p.slug}>
                  {p.name} ({p.slug})
                </option>
              ))}
            </select>
          </label>
          <Field
            label="Machine name"
            value={label}
            onChange={(e) => setLabel(e.target.value)}
            disabled={approve.isPending}
          />
          <div className="flex gap-2">
            <Button
              disabled={!profile || approve.isPending || deny.isPending}
              onClick={() => approve.mutate()}
            >
              {approve.isPending ? 'Approving…' : 'Approve'}
            </Button>
            <SecondaryButton
              className="w-full py-2"
              disabled={approve.isPending || deny.isPending}
              onClick={() => deny.mutate()}
            >
              {deny.isPending ? 'Denying…' : 'Deny'}
            </SecondaryButton>
          </div>
          {!profiles.isPending && !profiles.isError && !requestedIsYours && enrollment.requested_profile && (
            <p className="text-neutral-500">
              The terminal suggested “{enrollment.requested_profile}”, which isn’t one of your profiles.
            </p>
          )}
        </>
      )}
      {stepUp.dialog}
    </AuthCard>
  )
}
