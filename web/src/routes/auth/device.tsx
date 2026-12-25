import { useMutation, useQuery } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'

import { signInStateQuery } from '@/api/auth'
import {
  approveEnrollment,
  claimEnrollment,
  denyEnrollment,
  type Enrollment,
  normalizeUserCode,
  type Profile,
  profilesQuery,
} from '@/api/machines'
import { useStepUp } from '@/components/step-up'
import { AuthCard, Button, ErrorMessage, Field, SecondaryButton } from '@/components/ui'

export const Route = createFileRoute('/auth/device')({
  validateSearch: (search: Record<string, unknown>): { code?: string } => {
    const code = search.code
    return typeof code === 'string' && code.trim() ? { code: code.trim() } : {}
  },
  component: Device,
})

function Device() {
  const state = useQuery(signInStateQuery)
  if (state.isPending) {
    return (
      <AuthCard title="Approve a machine">
        <p className="text-neutral-500">Loading…</p>
      </AuthCard>
    )
  }
  if (state.data?.stage !== 'active') {
    return (
      <AuthCard title="Approve a machine">
        <p>Sign in first, then open this link again.</p>
        <Link to="/auth/sign-in" className="inline-block underline">
          Sign in
        </Link>
      </AuthCard>
    )
  }
  return <Entry />
}

/** Without a code in the link: type the one the terminal shows. Our field shows it as KXQM-BTRD. */
function Entry() {
  const { code } = Route.useSearch()
  const navigate = useNavigate()
  if (code) return <Approval userCode={code} />
  return (
    <AuthCard title="Approve a machine">
      <p>Type the code the terminal shows.</p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          const value = new FormData(e.currentTarget).get('code')
          const normalized = normalizeUserCode(typeof value === 'string' ? value : '')
          if (normalized) void navigate({ to: '/auth/device', search: { code: normalized } })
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
function Approval({ userCode }: { userCode: string }) {
  const claim = useMutation({ mutationFn: claimEnrollment })
  const started = useRef<string | null>(null)
  const claimOnce = claim.mutate
  useEffect(() => {
    if (started.current === userCode) return
    started.current = userCode
    claimOnce(userCode)
  }, [userCode, claimOnce])

  if (claim.isPending) {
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
        <Link to="/auth/device" className="inline-block underline">
          Try another code
        </Link>
      </AuthCard>
    )
  }
  return <Request enrollment={claim.data} />
}

const isCancel = (err: unknown) => err instanceof Error && err.message === 'Cancelled.'

function Request({ enrollment }: { enrollment: Enrollment }) {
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
      <p className="text-neutral-600 dark:text-neutral-400">
        Check that the hostname and IP are the machine you expect, and that the code matches what the terminal shows.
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
      <ErrorMessage error={profiles.error ?? (isCancel(approve.error) ? null : approve.error) ?? deny.error} />

      {decided && (
        <p role="alert" className="rounded-md bg-neutral-100 px-3 py-2 dark:bg-neutral-800">
          {expired
            ? 'This request has expired. Run quiver enroll again for a new code.'
            : 'This request has already been decided.'}
        </p>
      )}

      {!decided && noProfiles && (
        <p>You have no profiles yet. Create a profile first, then come back to approve this machine.</p>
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
