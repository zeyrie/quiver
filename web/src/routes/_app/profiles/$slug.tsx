import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useBlocker } from '@tanstack/react-router'
import { Check, Plus, Settings, Trash2, X } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'

import { instructionVersionsQuery, instructionsQuery, renderQuery, type Instruction } from '@/api/instructions'
import { machinesQuery, type MachineInfo } from '@/api/machines'
import {
  deleteProfile,
  invalidateProfiles,
  manifestQuery,
  type Profile,
  type ProfileItem,
  profileItemsQuery,
  profileQuery,
  profilesQuery,
  replaceItems,
  toItemInput,
  updateProfile,
} from '@/api/profiles'
import { skillsQuery } from '@/api/skills'
import { ErrorMessage } from '@/components/ui'
import { Editor } from '@/components/editor'
import { PageHeader, Section, selectClass } from '@/components/page'
import { useStatus } from '@/components/status'
import { isCancelled, useStepUp } from '@/components/step-up'
import { TargetBadges, TargetPicker } from '@/components/targets'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@/components/ui/command'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useArrivalAnnouncement } from '@/lib/history-state'
import { effectiveItems, pickable, type EffectiveItem, type ItemKind } from '@/lib/items'
import { fragmentNames, shortHash } from '@/lib/manifest-names'
import { errorCode, problemHint } from '@/lib/problems'
import { codexBlock, codexLevel } from '@/lib/codex'
import { formatBytes, utf8Size } from '@/lib/bytes'
import { agentsNote, canonicalTargets, instructionFile, targetLabel, TARGETS } from '@/lib/targets'

type Tab = 'items' | 'manifest' | 'machines' | 'settings'

interface DetailSearch {
  tab?: Tab
}

const tabs: Tab[] = ['items', 'manifest', 'machines', 'settings']

export const Route = createFileRoute('/_app/profiles/$slug')({
  validateSearch: (search: Record<string, unknown>): DetailSearch => {
    const tab = tabs.includes(search.tab as Tab) ? (search.tab as Tab) : undefined
    return tab ? { tab } : {}
  },
  component: ProfileDetailPage,
})

/** The route changes only its params between profiles, so the page keys its state (draft, settings) by slug. */
function ProfileDetailPage() {
  const { slug } = Route.useParams()
  return <ProfileDetail key={slug} slug={slug} />
}

/** Root profiles a profile may take as parent (one level of inheritance): those without a parent, minus itself. */
function parentChoices(profiles: readonly Profile[], self: string): Profile[] {
  return profiles.filter((p) => !p.parent && p.slug !== self)
}

function ProfileDetail({ slug }: { slug: string }) {
  const { tab = 'items' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const status = useStatus()
  const stepUp = useStepUp()
  const detail = useQuery(profileQuery(slug))
  const profiles = useQuery(profilesQuery)
  const items = useQuery(profileItemsQuery(slug))
  useArrivalAnnouncement(status.announce)

  const profile = detail.data
  const profileList = profiles.data ?? []
  const children = profileList.filter((p) => p.parent === slug)

  const setTab = (value: string) =>
    void navigate({ search: value === 'items' ? {} : { tab: value as Tab }, replace: true })

  if (detail.isPending) {
    return (
      <div className="p-6 md:p-8">
        <p className="text-sm text-muted-foreground">Loading…</p>
      </div>
    )
  }
  if (!profile) {
    return (
      <div className="mx-auto max-w-4xl p-6 md:p-8">
        <ErrorMessage error={detail.error ?? new Error('The profile could not be loaded.')} />
      </div>
    )
  }
  if (items.isPending) {
    return (
      <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
        <ProfileHeader profile={profile} />
        <p className="text-sm text-muted-foreground">Loading…</p>
      </div>
    )
  }
  if (items.isError || !items.data) {
    return (
      <div className="mx-auto max-w-4xl space-y-4 p-6 md:p-8">
        <ProfileHeader profile={profile} />
        <ErrorMessage error={items.error ?? new Error('The profile items could not be loaded.')} />
      </div>
    )
  }

  return (
    <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
      <ProfileHeader profile={profile} />
      <ErrorMessage error={profiles.error} />
      {status.node}
      {stepUp.dialog}

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="items">Items</TabsTrigger>
          <TabsTrigger value="manifest">Manifest</TabsTrigger>
          <TabsTrigger value="machines">Machines</TabsTrigger>
          <TabsTrigger value="settings">
            <Settings className="size-4" aria-hidden="true" />
            Settings
          </TabsTrigger>
        </TabsList>

        <TabsContent value="items" className="mt-4">
          <ItemsTab
            slug={slug}
            profile={profile}
            serverItems={items.data.items ?? []}
            revision={items.data.revision}
            announce={status.announce}
          />
        </TabsContent>

        <TabsContent value="manifest" className="mt-4">
          <ManifestTab slug={slug} serverItems={items.data.items ?? []} profile={profile} />
        </TabsContent>

        <TabsContent value="machines" className="mt-4">
          <MachinesTab slug={slug} />
        </TabsContent>

        <TabsContent value="settings" className="mt-4">
          <SettingsTab
            slug={slug}
            profile={profile}
            profiles={profileList}
            children={children}
            announce={status.announce}
          />
        </TabsContent>
      </Tabs>
    </div>
  )
}

function ProfileHeader({ profile }: { profile: Profile }) {
  return (
    <PageHeader
      title={<span>{profile.name}</span>}
      description={
        <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <span className="font-mono">{profile.slug}</span>
          <TargetBadges targets={profile.targets} />
          <span>revision {profile.revision}</span>
          {profile.parent && (
            <span>
              parent:{' '}
              <Link to="/profiles/$slug" params={{ slug: profile.parent }} className="underline">
                {profile.parent}
              </Link>
            </span>
          )}
        </span>
      }
    />
  )
}

/**
 * A new draft item of this profile (not yet on the server). The response type types `pin` as non-null, but the
 * server sends null for an unpinned item; an unsaved one is unpinned.
 */
function draftOwnItem(
  kind: ItemKind,
  ref: { id?: string; ref_id?: string; ref_slug: string; ref_label: string },
  mode: 'include' | 'exclude',
): ProfileItem {
  const now = new Date().toISOString()
  const refId = ref.id ?? ref.ref_id ?? ''
  // The server answers `pin: null` for an unpinned item; the generated response type types it as non-null.
  return {
    id: `draft:${kind}:${refId}:${mode}:${now}`,
    kind,
    ref_id: refId,
    ref_slug: ref.ref_slug,
    ref_label: ref.ref_label,
    mode,
    pin: null as unknown as ProfileItem['pin'],
    settings: {},
    created_at: now,
    updated_at: now,
  }
}

/** Own items compared order-insensitively for dirtiness: the PUT is a full replace, so order doesn't matter. */
function ownSignature(items: readonly ProfileItem[]): string {
  return JSON.stringify(
    items
      .map((it) => `${it.kind}:${it.ref_id}:${it.mode}:${JSON.stringify(it.pin ?? null)}:${JSON.stringify(it.settings ?? {})}`)
      .sort(),
  )
}

function ItemsTab({
  slug,
  profile,
  serverItems,
  revision,
  announce,
}: {
  slug: string
  profile: Profile
  serverItems: ProfileItem[]
  revision: number
  announce: (msg: string) => void
}) {
  const queryClient = useQueryClient()
  const parent = useQuery({ ...profileItemsQuery(profile.parent ?? ''), enabled: !!profile.parent })
  // Include archived ones: the picker leaves them out, and the items list marks the ones already in the profile.
  const skills = useQuery(skillsQuery(true))
  const instructions = useQuery(instructionsQuery(true))
  const [baseline, setBaseline] = useState<ProfileItem[]>(serverItems)
  const [draft, setDraft] = useState<ProfileItem[]>(serverItems)
  const [baseRevision, setBaseRevision] = useState(revision)
  const [stale, setStale] = useState<{ now: number | null; refreshError: unknown } | null>(null)

  // The draft is filled from the server only at mount and by Save/Reload: a background refetch (for example the
  // one that tells us the current revision after a 409) must never overwrite what the user is editing.

  const parentItems = parent.data?.items ?? []
  const effective = effectiveItems(draft, parentItems)
  const dirty = ownSignature(draft) !== ownSignature(baseline)

  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => dirty && current.pathname !== next.pathname,
    enableBeforeUnload: () => dirty,
    withResolver: true,
  })

  // Fragments in render order: the instruction list's position order, then slug. Unknown fragments go last.
  const positionOf = useMemo(() => {
    const map = new Map<string, number>()
    for (const f of instructions.data ?? []) map.set(f.slug, f.position)
    return map
  }, [instructions.data])

  const sortRows = (rows: EffectiveItem[], kind: ItemKind) => {
    if (kind === 'skill') return rows.slice().sort((a, b) => a.ref_slug.localeCompare(b.ref_slug))
    const pos = (r: EffectiveItem) => positionOf.get(r.ref_slug) ?? Number.MAX_SAFE_INTEGER
    return rows
      .slice()
      .sort((a, b) => pos(a) - pos(b) || a.ref_slug.localeCompare(b.ref_slug))
  }
  const skillRows = sortRows(effective.filter((r) => r.kind === 'skill'), 'skill')
  const fragmentRows = sortRows(effective.filter((r) => r.kind === 'instruction_fragment'), 'instruction_fragment')

  const addItem = (kind: ItemKind, entry: { id: string; slug: string; label: string }) => {
    if (draft.some((it) => it.kind === kind && it.ref_id === entry.id)) return
    const next = draftOwnItem(kind, { id: entry.id, ref_slug: entry.slug, ref_label: entry.label }, 'include')
    setDraft((d) => [...d, next])
  }
  const removeItem = (it: ProfileItem | undefined) => {
    if (!it) return
    setDraft((d) => d.filter((x) => x.id !== it.id))
  }
  /** Exclude here: an own exclude for a ref (only one item per kind and ref is allowed). */
  const excludeItem = (kind: ItemKind, ref: { ref_id: string; ref_slug: string; ref_label: string }, existing?: ProfileItem) => {
    if (existing) {
      setDraft((d) => d.map((x) => (x.id === existing.id ? { ...x, mode: 'exclude' } : x)))
      return
    }
    const next = draftOwnItem(kind, ref, 'exclude')
    setDraft((d) => [...d, next])
  }
  /** Include / Exclude toggle on an own include: turns it into an exclude (still an own item). */
  const toggleMode = (it: ProfileItem | undefined) => {
    if (!it) return
    setDraft((d) => d.map((x) => (x.id === it.id ? { ...x, mode: it.mode === 'include' ? 'exclude' : 'include' } : x)))
  }

  const save = useMutation({
    // `base` lets "Save mine on top" retry with the revision the profile is on now (after a 409 stale_revision).
    mutationFn: (base?: number) => replaceItems(slug, base ?? baseRevision, draft.map(toItemInput)),
    onSuccess: async (res) => {
      setBaseline(res.items ?? [])
      setDraft(res.items ?? [])
      setBaseRevision(res.revision)
      setStale(null)
      announce(`Saved, revision ${res.revision}`)
      await invalidateProfiles(queryClient)
    },
    onError: async (err) => {
      if (errorCode(err) !== 'stale_revision') return
      // The profile moved on: refetch the items for the current revision (and show the error if that fails).
      try {
        const fresh = await queryClient.fetchQuery({ ...profileItemsQuery(slug), staleTime: 0 })
        setStale({ now: fresh.revision, refreshError: null })
      } catch (refreshError) {
        setStale({ now: null, refreshError })
      }
    },
  })

  const reload = async () => {
    save.reset()
    try {
      const fresh = await queryClient.fetchQuery({ ...profileItemsQuery(slug), staleTime: 0 })
      setBaseline(fresh.items ?? [])
      setDraft(fresh.items ?? [])
      setBaseRevision(fresh.revision)
      setStale(null)
      announce(`Loaded revision ${fresh.revision}`)
    } catch (err) {
      setStale((s) => ({ now: s?.now ?? null, refreshError: err }))
    }
  }

  /** After a 409: refetch to get the profile's current revision, then save my draft on top of it (replaces theirs). */
  const saveOnTop = async () => {
    save.reset()
    try {
      const fresh = await queryClient.fetchQuery({ ...profileItemsQuery(slug), staleTime: 0 })
      save.mutate(fresh.revision)
    } catch (err) {
      setStale((s) => ({ now: s?.now ?? null, refreshError: err }))
    }
  }

  const saveHint = problemHint(errorCode(save.error))
  const saveCode = errorCode(save.error)

  const skillAll = skills.data ?? []
  const instructionAll = instructions.data ?? []
  const pickSkills = pickable(skillAll, draft, 'skill', (s) => !!s.archived_at)
  const pickFragments = pickable(instructionAll, draft, 'instruction_fragment', (f) => !!f.archived_at)
  // Archived skills and fragments the profile already includes still show in its items (and stay saveable): mark
  // them so a save isn't a surprise.
  const archivedIds = new Set<string>([
    ...skillAll.filter((s) => !!s.archived_at).map((s) => `skill:${s.id}`),
    ...instructionAll.filter((f) => !!f.archived_at).map((f) => `instruction_fragment:${f.id}`),
  ])

  return (
    <div className="space-y-4">
      {stale && (
        <div
          role="alert"
          className="space-y-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200"
        >
          <p>
            This profile changed while you were editing
            {stale.now !== null ? ` (now revision ${stale.now})` : ''}. Reload to see the changes; your unsaved
            picks are listed below.
          </p>
          {draft.length > 0 && (
            <ul className="list-disc pl-5 text-xs">
              {draft.map((it) => (
                <li key={it.id}>
                  {it.kind === 'skill' ? 'skill' : 'instruction fragment'} {it.ref_slug} ({it.mode})
                </li>
              ))}
            </ul>
          )}
          <ErrorMessage error={stale.refreshError} />
          <div className="flex flex-wrap items-start gap-3">
            <Button type="button" variant="outline" size="sm" onClick={() => void reload()} disabled={save.isPending}>
              Reload
            </Button>
            <div className="space-y-0.5">
              <Button type="button" size="sm" onClick={() => void saveOnTop()} disabled={save.isPending}>
                {save.isPending ? 'Saving…' : 'Save mine on top'}
              </Button>
              <p className="text-xs">replaces their changes</p>
            </div>
          </div>
        </div>
      )}

      {save.error != null && saveCode !== 'stale_revision' && (
        <div
          role="alert"
          className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300"
        >
          {saveHint && <p className="font-medium">{saveHint}</p>}
          <p>{save.error instanceof Error ? save.error.message : 'Something went wrong. Try again.'}</p>
        </div>
      )}

      <ErrorMessage error={parent.error} />

      <Section
        title="Skills"
        description="Reusable instruction sets installed into each tool's skills directory."
        actions={
          <AddPicker
            label="Add a skill"
            kind="skill"
            items={pickSkills.map((s) => ({ id: s.id, slug: s.slug, label: s.description }))}
            loading={skills.isPending}
            error={skills.error}
            onPick={(entry) => addItem('skill', entry)}
          />
        }
      >
        {skillRows.length === 0 ? (
          <p className="text-sm text-muted-foreground">No skills in this profile yet. Use “Add a skill” to pick some.</p>
        ) : (
          <ItemList
            rows={skillRows}
            archivedIds={archivedIds}
            onRemove={removeItem}
            onToggleMode={toggleMode}
            onExclude={excludeItem}
            onRemoveExclude={removeItem}
          />
        )}
      </Section>

      <Section
        title="Instructions"
        description={
          <span>
            Order is set on the{' '}
            <Link to="/instructions" className="underline">
              Instructions page
            </Link>{' '}
            and applies to every profile.
          </span>
        }
        actions={
          <AddPicker
            label="Add an instruction fragment"
            kind="instruction_fragment"
            items={pickFragments.map((f) => ({ id: f.id, slug: f.slug, label: f.title }))}
            loading={instructions.isPending}
            error={instructions.error}
            onPick={(entry) => addItem('instruction_fragment', entry)}
          />
        }
      >
        {fragmentRows.length === 0 ? (
          <p className="text-sm text-muted-foreground">No instruction fragments in this profile yet.</p>
        ) : (
          <ItemList
            rows={fragmentRows}
            archivedIds={archivedIds}
            onRemove={removeItem}
            onToggleMode={toggleMode}
            onExclude={excludeItem}
            onRemoveExclude={removeItem}
          />
        )}
      </Section>

      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" onClick={() => save.mutate(undefined)} disabled={!dirty || save.isPending}>
          {save.isPending ? 'Saving…' : 'Save items'}
        </Button>
        {dirty && (
          <span className="text-sm text-amber-700 dark:text-amber-400" aria-live="polite">
            Unsaved changes
          </span>
        )}
      </div>

      <UnsavedDialog blocker={blocker} description="Your changes to this profile's items haven't been saved." />
    </div>
  )
}

interface PickEntry {
  id: string
  slug: string
  label: string
}

function AddPicker({
  label,
  kind,
  items,
  loading,
  error,
  onPick,
}: {
  label: string
  kind: ItemKind
  items: PickEntry[]
  loading: boolean
  error: unknown
  onPick: (entry: PickEntry) => void
}) {
  const [open, setOpen] = useState(false)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button type="button" variant="outline" size="sm">
          <Plus className="size-4" aria-hidden="true" />
          {label}
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-80 p-0">
        <Command aria-label={label}>
          <CommandInput placeholder={kind === 'skill' ? 'Search skills…' : 'Search fragments…'} />
          <CommandList>
            {error != null ? (
              <div className="p-3">
                <ErrorMessage error={error} />
              </div>
            ) : loading ? (
              <p className="p-3 text-sm text-muted-foreground">Loading…</p>
            ) : items.length === 0 ? (
              <CommandEmpty>Nothing to add.</CommandEmpty>
            ) : (
              <CommandGroup>
                {items.map((entry) => (
                  <CommandItem
                    key={entry.id}
                    value={`${entry.slug} ${entry.label}`}
                    onSelect={() => {
                      onPick(entry)
                      setOpen(false)
                    }}
                  >
                    <div className="min-w-0">
                      <p className="truncate font-mono text-xs">{entry.slug}</p>
                      {entry.label && <p className="truncate text-xs text-muted-foreground">{entry.label}</p>}
                    </div>
                  </CommandItem>
                ))}
              </CommandGroup>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

function ItemList({
  rows,
  archivedIds,
  onRemove,
  onToggleMode,
  onExclude,
  onRemoveExclude,
}: {
  rows: EffectiveItem[]
  /** `kind:id` of the archived skills and fragments (from the lists with archived included). */
  archivedIds: ReadonlySet<string>
  onRemove: (item: ProfileItem | undefined) => void
  onToggleMode: (item: ProfileItem | undefined) => void
  onExclude: (kind: ItemKind, ref: { ref_id: string; ref_slug: string; ref_label: string }, existing?: ProfileItem) => void
  onRemoveExclude: (item: ProfileItem | undefined) => void
}) {
  return (
    <ul className="divide-y rounded-md border">
      {rows.map((row) => {
        const pinned = row.pin && row.pin.version !== undefined ? row.pin.version : null
        const label = row.ref_slug
        return (
          <li key={`${row.kind}:${row.ref_id}`} className="flex flex-wrap items-center gap-2 p-2 text-sm">
            <div className="min-w-0 flex-1">
              <p className={row.state === 'excluded' ? 'line-through text-muted-foreground' : ''}>
                <span className="font-mono">{row.ref_slug}</span>
                {row.state === 'inherited' && (
                  <Badge variant="secondary" className="ml-2">
                    inherited
                  </Badge>
                )}
                {row.state === 'excluded' && (
                  <Badge variant="outline" className="ml-2">
                    excluded
                  </Badge>
                )}
                {pinned !== null && (
                  <Badge variant="outline" className="ml-2">
                    pinned v {pinned}
                  </Badge>
                )}
                {archivedIds.has(`${row.kind}:${row.ref_id}`) && (
                  <Badge variant="outline" className="ml-2 border-amber-500 text-amber-700 dark:text-amber-400">
                    Archived
                  </Badge>
                )}
              </p>
              {row.ref_label && row.ref_label !== row.ref_slug && (
                <p className="truncate text-xs text-muted-foreground">{row.ref_label}</p>
              )}
              {row.state === 'excluded' && !row.inheritedToo && (
                <p className="text-xs text-muted-foreground">not inherited from the parent</p>
              )}
            </div>
            <div className="flex shrink-0 items-center gap-1">
              {row.state === 'own' && (
                <>
                  {row.inheritedToo && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => onToggleMode(row.item)}
                      aria-label={`Exclude ${label}`}
                    >
                      Exclude
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => onRemove(row.item)}
                    aria-label={`Remove ${label}`}
                  >
                    <X className="size-4" aria-hidden="true" />
                    Remove
                  </Button>
                </>
              )}
              {row.state === 'inherited' && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() =>
                    onExclude(
                      row.kind,
                      { ref_id: row.ref_id, ref_slug: row.ref_slug, ref_label: row.ref_label },
                    )
                  }
                  aria-label={`Exclude ${label} here`}
                >
                  Exclude here
                </Button>
              )}
              {row.state === 'excluded' && row.inheritedToo && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => onRemoveExclude(row.item)}
                  aria-label={`Stop excluding ${label}`}
                >
                  <Check className="size-4" aria-hidden="true" />
                  Stop excluding
                </Button>
              )}
              {row.state === 'excluded' && !row.inheritedToo && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => onRemoveExclude(row.item)}
                  aria-label={`Remove ${label}`}
                >
                  <X className="size-4" aria-hidden="true" />
                  Remove
                </Button>
              )}
            </div>
          </li>
        )
      })}
    </ul>
  )
}

interface BlockerLike {
  status: 'blocked' | 'idle'
  proceed?: () => void
  reset?: () => void
}

function UnsavedDialog({ blocker, description }: { blocker: BlockerLike; description: string }) {
  return (
    <AlertDialog open={blocker.status === 'blocked'} onOpenChange={(open) => !open && blocker.reset?.()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Discard unsaved changes?</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={() => blocker.reset?.()}>Stay</AlertDialogCancel>
          <AlertDialogAction onClick={() => blocker.proceed?.()}>Discard</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function ManifestTab({
  slug,
  serverItems,
  profile,
}: {
  slug: string
  serverItems: ProfileItem[]
  profile: Profile
}) {
  const manifest = useQuery(manifestQuery(slug))
  const instructions = useQuery(instructionsQuery(true))
  const parent = useQuery({ ...profileItemsQuery(profile.parent ?? ''), enabled: !!profile.parent })

  // Pinned fragments (this profile's own items, or its parent's) may point at older versions whose body hash
  // isn't the current one: load their version lists to name those bodies too. Only pinned fragments are fetched.
  const pinnedSlugs = useMemo(() => {
    const ownPinned = serverItems.filter((it) => it.kind === 'instruction_fragment' && it.pin).map((it) => it.ref_slug)
    const parentPinned = (parent.data?.items ?? [])
      .filter((it) => it.kind === 'instruction_fragment' && it.pin && it.mode === 'include')
      .map((it) => it.ref_slug)
    return [...new Set([...ownPinned, ...parentPinned])]
  }, [serverItems, parent.data])
  const versionQueries = useQueries({ queries: pinnedSlugs.map((s) => instructionVersionsQuery(s)) })
  const versionsBySlug: Record<string, { version: number; body_sha256: string }[]> = {}
  pinnedSlugs.forEach((s, i) => {
    const data = versionQueries[i]?.data
    if (data) versionsBySlug[s] = data
  })
  const versionsError = versionQueries.find((q) => q.error)?.error ?? null

  if (manifest.isPending) return <p className="text-sm text-muted-foreground">Loading…</p>
  if (manifest.isError) return <ErrorMessage error={manifest.error} />
  const m = manifest.data
  const fragments = instructions.data ?? []
  const targets = canonicalTargets(m.targets ?? [])

  return (
    <div className="space-y-4">
      <ErrorMessage error={instructions.error} />
      <ErrorMessage error={parent.error} />
      <ErrorMessage error={versionsError} />

      <Section title="Summary" description={`Profile revision ${m.revision}`}>
        <dl className="grid grid-cols-[10rem_1fr] gap-y-3 text-sm">
          <dt className="text-muted-foreground">Profile</dt>
          <dd className="font-mono">{m.profile}</dd>
          <dt className="text-muted-foreground">Targets</dt>
          <dd>
            <TargetBadges targets={m.targets} />
          </dd>
          <dt className="text-muted-foreground">Skills</dt>
          <dd>
            {(m.skills ?? []).length === 0 ? (
              <span className="text-muted-foreground">None</span>
            ) : (
              <ul className="space-y-1">
                {(m.skills ?? []).map((s) => (
                  <li key={s.id} className="flex flex-wrap items-center gap-2">
                    <Link to="/skills/$slug" params={{ slug: s.id }} className="font-mono underline-offset-2 hover:underline">
                      {s.id}
                    </Link>
                    <Badge variant="secondary">v{s.version}</Badge>
                    <span className="text-xs text-muted-foreground">{s.origin}</span>
                  </li>
                ))}
              </ul>
            )}
          </dd>
        </dl>
      </Section>

      <Section title="Instructions per target" description="In render order.">
        <div className="space-y-4">
          {targets.length === 0 && <p className="text-sm text-muted-foreground">This profile has no targets.</p>}
          {targets.map((target) => (
            <TargetManifest key={target} target={target} hashes={m.instructions?.[target] ?? []} fragments={fragments} versionsBySlug={versionsBySlug} />
          ))}
          {targets.includes('agents') && <p className="text-sm text-muted-foreground">~/.agents: {agentsNote}</p>}
        </div>
      </Section>

      <Section title="Rendered preview" description="What each tool would get from this profile, as the CLI renders it.">
        <PreviewList profileSlug={slug} targets={targets} />
      </Section>

      <Section title="Manifest" description="The resolved manifest the CLI would apply, as JSON.">
        <Editor label="Manifest JSON" value={JSON.stringify(m, null, 2)} readOnly minHeight="12rem" />
      </Section>
    </div>
  )
}

function TargetManifest({
  target,
  hashes,
  fragments,
  versionsBySlug,
}: {
  target: string
  hashes: string[]
  fragments: Instruction[]
  versionsBySlug: Record<string, { version: number; body_sha256: string }[]>
}) {
  const rows = fragmentNames(hashes, fragments, versionsBySlug)
  return (
    <div>
      <h3 className="text-sm font-medium">
        {targetLabel(target)} <span className="text-xs font-normal text-muted-foreground">· {rows.length} fragments</span>
      </h3>
      {rows.length === 0 ? (
        <p className="text-xs text-muted-foreground">No fragments.</p>
      ) : (
        <ul className="mt-1 space-y-1 text-sm">
          {rows.map((row, i) => (
            <li key={`${row.hash}:${i}`} className="flex flex-wrap items-center gap-2">
              {row.unknown || !row.slug ? (
                <span className="text-muted-foreground">unknown fragment, sha256:{shortHash(row.hash)}…</span>
              ) : (
                <>
                  <Link
                    to="/instructions/$slug"
                    params={{ slug: row.slug }}
                    search={{ tab: 'preview' }}
                    className="underline-offset-2 hover:underline"
                  >
                    {row.title}
                  </Link>
                  <span className="font-mono text-xs text-muted-foreground">{row.slug}</span>
                  <span className="text-xs">v{row.version}</span>
                </>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function PreviewList({ profileSlug, targets }: { profileSlug: string; targets: string[] }) {
  const shown = targets.filter((t) => t !== 'agents')
  if (shown.length === 0) return <p className="text-sm text-muted-foreground">No target to preview.</p>
  return (
    <div className="space-y-3">
      {shown.map((t) => (
        <PreviewCard key={t} profileSlug={profileSlug} target={t} />
      ))}
    </div>
  )
}

function PreviewCard({ profileSlug, target }: { profileSlug: string; target: string }) {
  const render = useQuery(renderQuery(profileSlug, target))
  const file = instructionFile(target)
  if (render.isPending) return <p className="text-sm text-muted-foreground">Loading preview…</p>
  if (render.isError) return <ErrorMessage error={render.error} />
  const content = render.data.content
  const isCodex = target === 'codex'
  const size = isCodex ? utf8Size(codexBlock(content)) : utf8Size(content)
  const level = isCodex ? codexLevel(size) : 'ok'
  return (
    <div className="rounded-md border p-3">
      <h3 className="flex flex-wrap items-center gap-2 text-sm font-medium">
        {targetLabel(target)}
        {level === 'near' && (
          <Badge variant="outline" className="border-amber-500 text-amber-700 dark:text-amber-400">
            near limit
          </Badge>
        )}
        {level === 'over' && <Badge variant="destructive">over limit</Badge>}
        {file && <span className="font-mono text-xs font-normal text-muted-foreground">{file}</span>}
      </h3>
      <p className="mt-1 text-xs text-muted-foreground">
        {formatBytes(size)} · Profile revision {render.data.revision} ·{' '}
        <span className="font-mono">{render.data.sha256.slice(0, 19)}…</span>
      </p>
      {level === 'near' && (
        <p role="alert" className="mt-2 rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:bg-amber-950 dark:text-amber-200">
          Close to Codex's 32 KiB limit ({formatBytes(size)} of 32 KiB). The limit also counts your own text in
          ~/.codex/AGENTS.md and project AGENTS.md files.
        </p>
      )}
      {level === 'over' && (
        <p role="alert" className="mt-2 rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300">
          Over Codex's 32 KiB limit: the CLI won't write it.
        </p>
      )}
    </div>
  )
}

function MachinesTab({ slug }: { slug: string }) {
  const machines = useQuery(machinesQuery)
  if (machines.isPending) return <p className="text-sm text-muted-foreground">Loading…</p>
  if (machines.isError) return <ErrorMessage error={machines.error} />
  const onProfile = machines.data.filter((m) => m.profile === slug)
  return (
    <Section
      title="Machines on this profile"
      description={
        <span>
          Approve, move or revoke machines on the{' '}
          <Link to="/machines" className="underline">
            Machines page
          </Link>
          .
        </span>
      }
    >
      {onProfile.length === 0 ? (
        <p className="text-sm text-muted-foreground">No machines are on this profile.</p>
      ) : (
        <ul className="divide-y rounded-md border">
          {onProfile.map((m) => (
            <MachineRow key={m.id} machine={m} />
          ))}
        </ul>
      )}
    </Section>
  )
}

function MachineRow({ machine }: { machine: MachineInfo }) {
  return (
    <li className="flex flex-wrap items-center gap-2 p-2 text-sm">
      <div className="min-w-0 flex-1">
        <p className="truncate font-medium">
          {machine.label}
          {machine.status === 'active' ? (
            <span className="ml-2 rounded bg-green-100 px-1.5 py-0.5 text-xs text-green-800">Active</span>
          ) : (
            <span className="ml-2 rounded bg-neutral-200 px-1.5 py-0.5 text-xs text-neutral-700 dark:bg-neutral-700 dark:text-neutral-200">
              Revoked
            </span>
          )}
        </p>
        <p className="text-muted-foreground">{machine.hostname}</p>
        <p className="text-xs text-muted-foreground">last seen {new Date(machine.last_seen_at).toLocaleString()}</p>
      </div>
    </li>
  )
}

/** What `deleteProfile` failed with, for the Settings tab's messages. */
function DeleteFailure({ profile, children, error }: { profile: Profile; children: Profile[]; error: unknown }) {
  const code = errorCode(error)
  const machines = useQuery(machinesQuery)
  if (code === 'profile_in_use') {
    const active = (machines.data ?? []).filter((m) => m.status === 'active' && m.profile === profile.slug)
    return (
      <div role="alert" className="space-y-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
        <p>Machines are still on this profile. Move them to another profile first.</p>
        {active.length > 0 && (
          <ul className="list-disc pl-5 text-xs">
            {active.map((m) => (
              <li key={m.id}>{m.label}</li>
            ))}
          </ul>
        )}
        <Link to="/machines" className="inline-block underline">
          Go to Machines
        </Link>
      </div>
    )
  }
  if (code === 'has_children') {
    return (
      <p role="alert" className="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:bg-amber-950 dark:text-amber-200">
        Other profiles inherit from this one: {children.length > 0 ? children.map((c) => c.name).join(', ') : 'see the profiles list'}. Change or delete them first.
      </p>
    )
  }
  return (
    <div role="alert" className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300">
      {problemHint(code) && <p className="font-medium">{problemHint(code)}</p>}
      <p>{error instanceof Error ? error.message : 'Something went wrong. Try again.'}</p>
    </div>
  )
}

function SettingsTab({
  slug,
  profile,
  profiles,
  children,
  announce,
}: {
  slug: string
  profile: Profile
  profiles: Profile[]
  children: Profile[]
  announce: (msg: string) => void
}) {
  const queryClient = useQueryClient()
  const navigate = Route.useNavigate()
  const stepUp = useStepUp()
  const [name, setName] = useState(profile.name)
  const [parent, setParent] = useState(profile.parent ?? '')
  const [targets, setTargets] = useState<string[] | null>(profile.targets ?? [...TARGETS])
  const [confirm, setConfirm] = useState(false)
  const hasChildren = children.length > 0
  const parents = parentChoices(profiles, slug)

  useEffect(() => {
    setName(profile.name)
    setParent(profile.parent ?? '')
    setTargets(profile.targets ?? [...TARGETS])
  }, [profile.name, profile.parent, profile.targets])

  // Send only what changed, targets in canonical order.
  const canonical = TARGETS.filter((t) => (targets ?? []).includes(t))
  const originalTargets = TARGETS.filter((t) => (profile.targets ?? [...TARGETS]).includes(t))
  const nameChanged = name !== profile.name
  const parentChanged = parent !== (profile.parent ?? '')
  const targetsChanged = JSON.stringify(canonical) !== JSON.stringify(originalTargets)
  const changed = nameChanged || parentChanged || targetsChanged

  const save = useMutation({
    mutationFn: () => {
      const input: { name?: string; parent?: string; targets?: string[] } = {}
      if (nameChanged) input.name = name
      if (parentChanged) input.parent = parent
      if (targetsChanged) input.targets = canonical
      return updateProfile(slug, input)
    },
    onSuccess: async () => {
      announce('Saved')
      await invalidateProfiles(queryClient)
    },
  })

  const del = useMutation({
    mutationFn: () => stepUp.run(() => deleteProfile(slug)),
    onSuccess: async () => {
      setConfirm(false)
      await invalidateProfiles(queryClient)
      void navigate({ to: '/profiles', search: {}, state: { announce: 'Deleted' } })
    },
  })

  const saveHint = problemHint(errorCode(save.error))

  return (
    <div className="space-y-4">
      <Section title="Details">
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            save.mutate()
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="profile-name">Name</Label>
            <Input id="profile-name" value={name} onChange={(e) => setName(e.target.value)} />
            <p className="text-xs text-muted-foreground">
              The slug is the profile's permanent ID: <span className="font-mono">{slug}</span>
            </p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="profile-parent">Parent</Label>
            <select
              id="profile-parent"
              className={selectClass}
              value={parent}
              disabled={hasChildren}
              onChange={(e) => setParent(e.target.value)}
            >
              <option value="">None</option>
              {parents.map((p) => (
                <option key={p.slug} value={p.slug}>
                  {p.name} ({p.slug})
                </option>
              ))}
              {parent && !parents.some((p) => p.slug === parent) && <option value={parent}>{parent}</option>}
            </select>
            {hasChildren && (
              <p className="text-xs text-muted-foreground">
                Other profiles inherit from this one ({children.map((c) => c.name).join(', ')}), so it can't have a
                parent itself.
              </p>
            )}
          </div>
          <TargetPicker value={targets} onChange={setTargets} legend="Targets" />
          {save.error != null && (
            <div role="alert" className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300">
              {saveHint && <p className="font-medium">{saveHint}</p>}
              <p>{save.error instanceof Error ? save.error.message : 'Something went wrong. Try again.'}</p>
            </div>
          )}
          <Button type="submit" disabled={save.isPending || !changed}>
            {save.isPending ? 'Saving…' : 'Save'}
          </Button>
        </form>
      </Section>

      <Section title="Delete profile">
        <p className="mb-3 text-sm text-muted-foreground">
          Deletes the profile and its items. Machines on it must be moved first, and other profiles inheriting from
          it must be changed or deleted first.
        </p>
        {del.error != null && !isCancelled(del.error) && (
          <div className="mb-3">
            <DeleteFailure profile={profile} children={children} error={del.error} />
          </div>
        )}
        <Button type="button" variant="destructive" onClick={() => setConfirm(true)}>
          <Trash2 className="size-4" aria-hidden="true" />
          Delete profile
        </Button>
      </Section>

      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete this profile?</AlertDialogTitle>
            <AlertDialogDescription>
              This deletes the profile “{profile.name}” and its items. It can't be undone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel onClick={() => setConfirm(false)}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={(e) => {
                e.preventDefault()
                setConfirm(false)
                del.mutate()
              }}
            >
              Delete
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {stepUp.dialog}
    </div>
  )
}
