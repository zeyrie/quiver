import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { useState } from 'react'

import {
  enrollmentsQuery,
  type MachineInfo,
  machinesQuery,
  moveMachine,
  renameMachine,
  revokeMachine,
} from '@/api/machines'
import { profilesQuery } from '@/api/profiles'
import { PageHeader } from '@/components/page'
import { isCancelled, useStepUp } from '@/components/step-up'
import { ErrorMessage, Field, SecondaryButton } from '@/components/ui'

export const Route = createFileRoute('/_app/machines')({
  component: Machines,
})

const selectClass =
  'rounded-md border border-neutral-300 bg-transparent px-3 py-1.5 text-sm outline-none focus:border-neutral-900 dark:border-neutral-700 dark:focus:border-neutral-100'
const inputClass =
  'w-full rounded-md border border-neutral-300 bg-transparent px-3 py-1.5 outline-none focus:border-neutral-900 dark:border-neutral-700 dark:focus:border-neutral-100'

function Machines() {
  const machines = useQuery(machinesQuery)
  const pending = useQuery(enrollmentsQuery)
  const waiting = pending.data ?? []
  return (
    <div className="mx-auto max-w-4xl p-6 md:p-8">
      <PageHeader title="Machines" description="Computers enrolled to sync your profiles." />
      <div className="mt-4">
        <ErrorMessage error={machines.error} />
      </div>

      {waiting.length > 0 && (
        <section className="mt-6 rounded-xl border border-neutral-200 p-4 dark:border-neutral-800">
          <h2 className="text-sm font-semibold">Waiting for approval</h2>
          <ul className="mt-2 divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
            {waiting.map((e) => (
              <li key={e.id} className="py-2">
                <p className="font-medium">{e.hostname}</p>
                <p className="text-neutral-500">
                  {e.platform} · expires {new Date(e.expires_at).toLocaleString()}
                </p>
              </li>
            ))}
          </ul>
          <Link to="/auth/device" className="mt-2 inline-block text-sm underline">
            Approve a machine
          </Link>
        </section>
      )}

      <ul className="mt-6 divide-y divide-neutral-200 rounded-xl border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {machines.data?.map((m) => <MachineRow key={m.id} machine={m} />)}
        {machines.isSuccess && machines.data.length === 0 && (
          <li className="p-4 text-sm text-neutral-500">
            No machines yet. Run <span className="font-mono">quiver enroll</span> on a computer, then{' '}
            <Link to="/auth/device" className="underline">
              approve it
            </Link>
            .
          </li>
        )}
      </ul>
    </div>
  )
}

type Edit = 'none' | 'rename' | 'profile' | 'revoke'

function MachineRow({ machine }: { machine: MachineInfo }) {
  const queryClient = useQueryClient()
  const profiles = useQuery(profilesQuery)
  const stepUp = useStepUp()
  const [edit, setEdit] = useState<Edit>('none')
  const [label, setLabel] = useState(machine.label)
  const [profile, setProfile] = useState(machine.profile ?? '')
  const [reason, setReason] = useState('')

  const done = () => queryClient.invalidateQueries({ queryKey: machinesQuery.queryKey })
  const close = () => setEdit('none')

  const rename = useMutation({
    mutationFn: () => renameMachine(machine.id, label.trim()),
    onSuccess: async () => {
      close()
      await done()
    },
  })
  const move = useMutation({
    mutationFn: () => moveMachine(machine.id, profile),
    onSuccess: async () => {
      close()
      await done()
    },
  })
  const revoke = useMutation({
    mutationFn: () => stepUp.run(() => revokeMachine(machine.id, reason.trim() || undefined)),
    onSuccess: async () => {
      close()
      await done()
    },
  })
  const error = rename.error ?? move.error ?? revoke.error
  const active = machine.status === 'active'

  const profileName = (slug: string | null) => {
    if (!slug) return 'no profile'
    return profiles.data?.find((p) => p.slug === slug)?.name ?? slug
  }
  const list = profiles.data ?? []
  // Keep the machine's current profile in the list even if it has since been deleted.
  const profileChoices =
    !machine.profile || list.some((p) => p.slug === machine.profile)
      ? list
      : [{ slug: machine.profile, name: machine.profile }, ...list]

  return (
    <li className="p-4 text-sm">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <p className="truncate font-medium">
            {machine.label}
            {active ? (
              <span className="ml-2 rounded bg-green-100 px-1.5 py-0.5 text-xs text-green-800">Active</span>
            ) : (
              <span className="ml-2 rounded bg-neutral-200 px-1.5 py-0.5 text-xs text-neutral-700 dark:bg-neutral-700 dark:text-neutral-200">
                Revoked{machine.revoke_reason === 'user' ? ' in the console' : machine.revoke_reason === 'inactive' ? ' after 90 days unused' : machine.revoke_reason === 'unenrolled' ? ' by quiver unenroll on the machine' : ''}
              </span>
            )}
          </p>
          <p className="text-neutral-500">
            {machine.hostname} · {machine.platform} · {profileName(machine.profile)}
          </p>
          <p className="text-neutral-500">
            last seen {new Date(machine.last_seen_at).toLocaleString()}
            {machine.last_applied_revision !== null && ` · applied revision ${machine.last_applied_revision}`}
            {machine.cli_version && ` · CLI ${machine.cli_version}`}
          </p>
          <p className="font-mono text-xs text-neutral-500">{machine.fingerprint}</p>
          {!active && machine.revoked_at && (
            <p className="text-neutral-500">revoked {new Date(machine.revoked_at).toLocaleString()}</p>
          )}
        </div>
        {active && edit === 'none' && (
          <div className="flex shrink-0 gap-2">
            <SecondaryButton onClick={() => setEdit('rename')}>Rename</SecondaryButton>
            <SecondaryButton onClick={() => setEdit('profile')}>Change profile</SecondaryButton>
            <SecondaryButton onClick={() => setEdit('revoke')}>Revoke</SecondaryButton>
          </div>
        )}
      </div>

      {edit === 'rename' && (
        <form
          className="mt-3 space-y-2"
          onSubmit={(e) => {
            e.preventDefault()
            rename.mutate()
          }}
        >
          <Field label="Name" value={label} autoFocus onChange={(e) => setLabel(e.target.value)} />
          <div className="flex gap-2">
            <SecondaryButton type="submit" disabled={rename.isPending || !label.trim()}>
              {rename.isPending ? 'Saving…' : 'Save'}
            </SecondaryButton>
            <SecondaryButton type="button" onClick={close} disabled={rename.isPending}>
              Cancel
            </SecondaryButton>
          </div>
        </form>
      )}

      {edit === 'profile' && (
        <form
          className="mt-3 space-y-2"
          onSubmit={(e) => {
            e.preventDefault()
            move.mutate()
          }}
        >
          <label className="block">
            <span className="mb-1 block text-neutral-600 dark:text-neutral-400">Profile</span>
            <select className={selectClass} value={profile} onChange={(e) => setProfile(e.target.value)}>
              {!machine.profile && <option value="">Choose a profile</option>}
              {profileChoices.map((p) => (
                <option key={p.slug} value={p.slug}>
                  {p.name} ({p.slug})
                </option>
              ))}
            </select>
          </label>
          <div className="flex gap-2">
            <SecondaryButton type="submit" disabled={move.isPending || !profile || profile === machine.profile}>
              {move.isPending ? 'Saving…' : 'Save'}
            </SecondaryButton>
            <SecondaryButton type="button" onClick={close} disabled={move.isPending}>
              Cancel
            </SecondaryButton>
          </div>
        </form>
      )}

      {edit === 'revoke' && (
        <form
          className="mt-3 space-y-2"
          onSubmit={(e) => {
            e.preventDefault()
            revoke.mutate()
          }}
        >
          <p>
            Revoke <span className="font-medium">{machine.label}</span>? Its token stops working at once.
          </p>
          <label className="block">
            <span className="mb-1 block text-neutral-600 dark:text-neutral-400">Reason (optional)</span>
            <input
              className={inputClass}
              autoFocus
              value={reason}
              onChange={(e) => setReason(e.target.value)}
            />
          </label>
          <div className="flex gap-2">
            <SecondaryButton type="submit" disabled={revoke.isPending}>
              {revoke.isPending ? 'Revoking…' : 'Revoke'}
            </SecondaryButton>
            <SecondaryButton type="button" onClick={close} disabled={revoke.isPending}>
              Cancel
            </SecondaryButton>
          </div>
        </form>
      )}

      {/* Cancelling the step-up dialog isn't an error to show. */}
      <div className="mt-2">
        <ErrorMessage error={isCancelled(error) ? null : error} />
      </div>
      {stepUp.dialog}
    </li>
  )
}
