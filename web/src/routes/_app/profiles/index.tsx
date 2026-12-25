import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'
import { Plus } from 'lucide-react'
import { useEffect, useState } from 'react'

import { machinesQuery } from '@/api/machines'
import { createProfile, invalidateProfiles, type Profile, profilesQuery } from '@/api/profiles'
import { PageHeader, selectClass } from '@/components/page'
import { useStatus } from '@/components/status'
import { TargetBadges, TargetPicker } from '@/components/targets'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { ErrorMessage } from '@/components/ui'
import { useArrivalAnnouncement } from '@/lib/history-state'
import { errorCode, problemHint } from '@/lib/problems'
import { TARGETS } from '@/lib/targets'

interface ProfilesSearch {
  new?: boolean
}

export const Route = createFileRoute('/_app/profiles/')({
  validateSearch: (search: Record<string, unknown>): ProfilesSearch =>
    search.new === true || search.new === 'true' ? { new: true } : {},
  component: Profiles,
})

function Profiles() {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const status = useStatus()
  useArrivalAnnouncement(status.announce)
  const list = useQuery(profilesQuery)
  const machines = useQuery(machinesQuery)
  const profiles = list.data ?? []
  const allMachines = machines.data ?? []

  const activeOn = (slug: string) =>
    allMachines.filter((m) => m.status === 'active' && m.profile === slug).length
  const nameOf = (slug: string | null) => (!slug ? null : (profiles.find((p) => p.slug === slug)?.name ?? slug))

  const closeDialog = () => {
    if (search.new) void navigate({ to: '/profiles', search: {}, replace: true })
  }

  return (
    <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
      <PageHeader
        title="Profiles"
        description="What each machine gets: skills, instruction fragments and the tools they apply to."
        actions={
          <Button asChild>
            <Link to="/profiles" search={{ new: true }}>
              <Plus className="size-4" aria-hidden="true" />
              New profile
            </Link>
          </Button>
        }
      />

      <ErrorMessage error={list.error} />
      <ErrorMessage error={machines.error} />
      {status.node}

      {list.isSuccess && profiles.length === 0 ? (
        <div className="rounded-xl border p-6 text-sm text-muted-foreground">
          No profiles yet.{' '}
          <Link to="/profiles" search={{ new: true }} className="underline">
            Create one
          </Link>
          .
        </div>
      ) : (
        <div className="overflow-x-auto rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Slug</TableHead>
                <TableHead>Parent</TableHead>
                <TableHead>Targets</TableHead>
                <TableHead>Revision</TableHead>
                <TableHead>Machines</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {profiles.map((p) => (
                <ProfileRow
                  key={p.slug}
                  profile={p}
                  parentName={nameOf(p.parent)}
                  machines={machines.isSuccess ? activeOn(p.slug) : null}
                />
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      <NewProfileDialog
        open={search.new === true}
        profiles={profiles}
        onClose={closeDialog}
        onCreated={(profile) => {
          void navigate({
            to: '/profiles/$slug',
            params: { slug: profile.slug },
            search: {},
            state: { announce: 'Created' },
          })
        }}
      />
    </div>
  )
}

function ProfileRow({
  profile,
  parentName,
  machines,
}: {
  profile: Profile
  parentName: string | null
  machines: number | null
}) {
  return (
    <TableRow>
      <TableCell>
        <Link
          to="/profiles/$slug"
          params={{ slug: profile.slug }}
          className="font-medium underline-offset-2 hover:underline"
        >
          {profile.name}
        </Link>
      </TableCell>
      <TableCell className="font-mono text-xs">{profile.slug}</TableCell>
      <TableCell>
        {profile.parent ? (
          <Link to="/profiles/$slug" params={{ slug: profile.parent }} className="underline-offset-2 hover:underline">
            {parentName ?? profile.parent}
          </Link>
        ) : (
          <span className="text-muted-foreground">—</span>
        )}
      </TableCell>
      <TableCell>
        <TargetBadges targets={profile.targets} />
      </TableCell>
      <TableCell className="whitespace-nowrap">{profile.revision}</TableCell>
      <TableCell>{machines === null ? '—' : machines}</TableCell>
    </TableRow>
  )
}

/** The slugs a new child profile could take as parent: the root profiles (one level of inheritance only). */
function rootProfiles(profiles: readonly Profile[], except?: string): Profile[] {
  return profiles.filter((p) => !p.parent && p.slug !== except)
}

function NewProfileDialog({
  open,
  profiles,
  onClose,
  onCreated,
}: {
  open: boolean
  profiles: Profile[]
  onClose: () => void
  onCreated: (profile: Profile) => void
}) {
  const queryClient = useQueryClient()
  const [slug, setSlug] = useState('')
  const [name, setName] = useState('')
  const [parent, setParent] = useState('')
  const [targets, setTargets] = useState<string[]>([...TARGETS])
  const roots = rootProfiles(profiles)

  // Every time the dialog opens it starts empty. Targets default to the four for a root, and follow the parent
  // for a child.
  useEffect(() => {
    if (!open) return
    setSlug('')
    setName('')
    setParent('')
    setTargets([...TARGETS])
    create.reset()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  const create = useMutation({
    mutationFn: () =>
      createProfile({
        slug,
        name,
        parent: parent || undefined,
        targets: TARGETS.filter((t) => targets.includes(t)),
      }),
    onSuccess: async (profile) => {
      await invalidateProfiles(queryClient)
      onCreated(profile)
    },
  })

  const chooseParent = (value: string) => {
    setParent(value)
    const chosen = roots.find((p) => p.slug === value)
    setTargets(chosen ? [...TARGETS.filter((t) => (chosen.targets ?? []).includes(t))] : [...TARGETS])
  }

  const hint = problemHint(errorCode(create.error))

  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>New profile</DialogTitle>
          <DialogDescription>
            A profile says what a machine gets: skills, instruction fragments and which tools they apply to.
          </DialogDescription>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            create.mutate()
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="new-profile-slug">Slug</Label>
            <Input
              id="new-profile-slug"
              value={slug}
              onChange={(e) => setSlug(e.target.value)}
              className="font-mono"
              placeholder="personal"
              pattern="[a-z0-9-]+"
              maxLength={64}
              autoFocus
            />
            <p className="text-xs text-muted-foreground">Lowercase letters, digits and single hyphens (a-z0-9-), at most 64 characters.</p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="new-profile-name">Name</Label>
            <Input id="new-profile-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="Personal" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="new-profile-parent">Parent</Label>
            <select
              id="new-profile-parent"
              className={selectClass}
              value={parent}
              onChange={(e) => chooseParent(e.target.value)}
            >
              <option value="">None</option>
              {roots.map((p) => (
                <option key={p.slug} value={p.slug}>
                  {p.name} ({p.slug})
                </option>
              ))}
            </select>
            <p className="text-xs text-muted-foreground">
              A child inherits its parent's items and can exclude them or add its own.
            </p>
          </div>
          <TargetPicker value={targets} onChange={setTargets} />
          {create.error != null && (
            <div role="alert" className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300">
              {hint && <p className="font-medium">{hint}</p>}
              <p>{create.error instanceof Error ? create.error.message : 'Something went wrong. Try again.'}</p>
            </div>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={create.isPending || !slug.trim() || !name.trim()}>
              {create.isPending ? 'Creating…' : 'Create'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
