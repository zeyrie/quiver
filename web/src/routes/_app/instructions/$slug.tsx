import { type QueryClient, useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useBlocker } from '@tanstack/react-router'
import { History, Pencil, RotateCcw, Settings, TriangleAlert } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'

import { blobQuery } from '@/api/blobs'
import {
  archiveInstruction,
  instructionQuery,
  instructionVersionsQuery,
  invalidateLibrary,
  renderQuery,
  saveInstructionVersion,
  unarchiveInstruction,
  updateInstruction,
  type InstructionVersion,
} from '@/api/instructions'
import { profileItemsQuery, profilesQuery } from '@/api/profiles'
import { DiffView } from '@/components/diff-view'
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
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ErrorMessage } from '@/components/ui'
import { decodeText, formatBytes, utf8Size } from '@/lib/bytes'
import { codexBlock, codexLevel } from '@/lib/codex'
import { useArrivalAnnouncement } from '@/lib/history-state'
import { agentsNote, canonicalTargets, instructionFile, targetLabel } from '@/lib/targets'

type Tab = 'edit' | 'preview' | 'history' | 'settings'

interface DetailSearch {
  tab?: Tab
}

const tabs: Tab[] = ['edit', 'preview', 'history', 'settings']

export const Route = createFileRoute('/_app/instructions/$slug')({
  validateSearch: (search: Record<string, unknown>): DetailSearch => {
    const tab = tabs.includes(search.tab as Tab) ? (search.tab as Tab) : undefined
    return tab ? { tab } : {}
  },
  component: InstructionDetailPage,
})

/** The route changes only its params between fragments, so the page keys its state (draft, note, conflict) by slug. */
function InstructionDetailPage() {
  const { slug } = Route.useParams()
  return <InstructionDetail key={slug} slug={slug} />
}

interface Draft {
  text: string
  baseVersion: number
}

interface Conflict {
  theirVersion: number
  theirTime: string
  theirBody: string
}

function isApiCode(err: unknown, code: string): boolean {
  return typeof err === 'object' && err !== null && (err as { code?: unknown }).code === code
}

function InstructionDetail({ slug }: { slug: string }) {
  const { tab = 'edit' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const queryClient = useQueryClient()
  const status = useStatus()
  const stepUp = useStepUp()
  const detail = useQuery(instructionQuery(slug))
  // "Created version 1" from the New page travels in the history state, because that page unmounts first.
  useArrivalAnnouncement(status.announce)

  const [draft, setDraft] = useState<Draft | null>(null)
  const [savedText, setSavedText] = useState<string | null>(null)
  const [note, setNote] = useState('')
  const [conflict, setConflict] = useState<Conflict | null>(null)
  // The refetch after 409 stale_version failed: the error to show, next to a line that the draft is kept.
  const [conflictRefreshError, setConflictRefreshError] = useState<unknown>(null)

  const instruction = detail.data?.instruction
  const archived = !!instruction?.archived_at

  // Initialise the draft from the first load; a later refetch never overwrites what the user is editing.
  useEffect(() => {
    if (!detail.data) return
    setDraft((d) => d ?? { text: detail.data.body, baseVersion: detail.data.current.version })
    setSavedText((s) => s ?? detail.data.body)
  }, [detail.data])

  const dirty = !!draft && savedText !== null && draft.text !== savedText

  // Leaving the page (not just switching the ?tab) with unsaved changes asks first.
  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => dirty && current.pathname !== next.pathname,
    enableBeforeUnload: () => dirty,
    withResolver: true,
  })

  const save = useMutation({
    mutationFn: (base: Draft) => saveInstructionVersion(slug, { body: base.text, message: note, baseVersion: base.baseVersion }),
    onSuccess: async (version, base) => {
      setDraft({ text: base.text, baseVersion: version.version })
      setSavedText(base.text)
      setNote('')
      setConflict(null)
      setConflictRefreshError(null)
      status.announce(`Saved version ${version.version}.`)
      await invalidateLibrary(queryClient)
    },
    onError: async (err, base) => {
      if (!isApiCode(err, 'stale_version')) return
      // Keep my draft; fetch theirs so the conflict panel can diff them. The GET answers with the new current.
      setConflictRefreshError(null)
      try {
        const fresh = await detail.refetch()
        const data = fresh.data
        if (fresh.isError || !data) throw fresh.error ?? new Error('The current version could not be loaded.')
        setConflict({ theirVersion: data.current.version, theirTime: data.current.created_at, theirBody: data.body })
        setDraft({ text: base.text, baseVersion: base.baseVersion })
      } catch (refreshError) {
        // The panel can't show theirs, but the draft stays and the person is told: never fail silently.
        setConflictRefreshError(refreshError)
      }
    },
  })

  const restore = useMutation({
    mutationFn: () => stepUp.run(() => unarchiveInstruction(slug)),
    onSuccess: async () => {
      status.announce('Restored')
      await invalidateLibrary(queryClient)
    },
  })

  const setTab = (value: string) =>
    void navigate({ search: value === 'edit' ? {} : { tab: value as Tab }, replace: true })

  if (detail.isPending) {
    return (
      <div className="p-6 md:p-8">
        <p className="text-sm text-muted-foreground">Loading…</p>
      </div>
    )
  }
  // Show the fetch error only when there is nothing to show yet; a failed refetch (after a conflict) keeps the
  // page and the draft, and its error is shown next to the conflict.
  if (!detail.data || !instruction || !draft || savedText === null) {
    return (
      <div className="mx-auto max-w-4xl p-6 md:p-8">
        <ErrorMessage error={detail.error ?? new Error('The fragment could not be loaded.')} />
      </div>
    )
  }

  return (
    <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
      <PageHeader
        title={
          <span>
            {instruction.title}
            {archived && (
              <Badge variant="outline" className="ml-2 align-middle">
                Archived
              </Badge>
            )}
          </span>
        }
        description={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="font-mono">{instruction.slug}</span>
            <TargetBadges targets={instruction.targets} />
            <span>{formatBytes(instruction.size)}</span>
            <span>v{instruction.current_version}</span>
          </span>
        }
      />

      {archived && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
          <span>This fragment is archived. It is left out of every profile's instructions until it is restored.</span>
          <Button size="sm" variant="outline" onClick={() => restore.mutate()} disabled={restore.isPending}>
            <RotateCcw className="size-4" aria-hidden="true" />
            Restore
          </Button>
        </div>
      )}

      <ErrorMessage error={restore.error && !isCancelled(restore.error) ? restore.error : null} />
      {status.node}
      {stepUp.dialog}

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="edit">
            <Pencil className="size-4" aria-hidden="true" />
            Edit
          </TabsTrigger>
          <TabsTrigger value="preview">Preview</TabsTrigger>
          <TabsTrigger value="history">
            <History className="size-4" aria-hidden="true" />
            History
          </TabsTrigger>
          <TabsTrigger value="settings">
            <Settings className="size-4" aria-hidden="true" />
            Settings
          </TabsTrigger>
        </TabsList>

        <TabsContent value="edit" className="mt-4 space-y-3">
          {archived && (
            <p className="text-sm text-muted-foreground">
              Archived fragments are read-only. Restore it to edit or save a new version.
            </p>
          )}
          {conflict && (
            <ConflictPanel
              conflict={conflict}
              mine={draft.text}
              onUseTheirs={() => {
                setDraft({ text: conflict.theirBody, baseVersion: conflict.theirVersion })
                setSavedText(conflict.theirBody)
                setConflict(null)
                setNote('')
                save.reset()
                status.announce(`Loaded version ${conflict.theirVersion}.`)
              }}
              onSaveMine={() => {
                const base = { text: draft.text, baseVersion: conflict.theirVersion }
                setConflict(null)
                save.mutate(base)
              }}
              saving={save.isPending}
            />
          )}
          <Editor
            label="Body"
            value={draft.text}
            onChange={(text) => setDraft((d) => (d ? { text, baseVersion: d.baseVersion } : d))}
            markdown
            readOnly={archived}
            onSave={() => {
              if (!archived && dirty && !save.isPending) save.mutate(draft)
            }}
          />
          <div className="flex flex-wrap items-end gap-3">
            <div className="min-w-48 flex-1 space-y-1.5">
              <Label htmlFor="note">Note (optional)</Label>
              <Input
                id="note"
                value={note}
                onChange={(e) => setNote(e.target.value)}
                placeholder="What changed in this version"
                disabled={archived}
              />
            </div>
            <Button type="button" onClick={() => save.mutate(draft)} disabled={archived || !dirty || save.isPending}>
              {save.isPending ? 'Saving…' : 'Save'}
            </Button>
            {dirty && (
              <span className="pb-2 text-sm text-amber-700 dark:text-amber-400" aria-live="polite">
                Unsaved changes
              </span>
            )}
          </div>
          {conflictRefreshError != null && (
            <div role="alert" className="space-y-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
              <p>Someone else saved a newer version while you were editing. Your text is still here.</p>
              <ErrorMessage error={conflictRefreshError} />
            </div>
          )}
          {!conflict && !conflictRefreshError && (
            <ErrorMessage error={isApiCode(save.error, 'stale_version') ? null : save.error} />
          )}
        </TabsContent>

        <TabsContent value="preview" className="mt-4">
          <PreviewTab slug={slug} />
        </TabsContent>

        <TabsContent value="history" className="mt-4">
          <HistoryTab
            slug={slug}
            onLoad={(text, version) => {
              setDraft((d) => (d ? { text, baseVersion: d.baseVersion } : d))
              setNote(`Restore version ${version}`)
              setConflict(null)
              void navigate({ search: {}, replace: true })
            }}
          />
        </TabsContent>

        <TabsContent value="settings" className="mt-4">
          <SettingsTab
            slug={slug}
            initialTitle={instruction.title}
            initialTargets={instruction.targets}
            archived={archived}
            announce={status.announce}
          />
        </TabsContent>
      </Tabs>

      <UnsavedDialog blocker={blocker} />
    </div>
  )
}

function ConflictPanel({
  conflict,
  mine,
  onUseTheirs,
  onSaveMine,
  saving,
}: {
  conflict: Conflict
  mine: string
  onUseTheirs: () => void
  onSaveMine: () => void
  saving: boolean
}) {
  return (
    <div
      role="alert"
      className="space-y-3 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200"
    >
      <p>
        Someone else saved version {conflict.theirVersion} of this fragment (at{' '}
        <time dateTime={conflict.theirTime}>{new Date(conflict.theirTime).toLocaleString()}</time>) while you were
        editing. Your text is still here.
      </p>
      <DiffView
        a={conflict.theirBody}
        b={mine}
        aLabel={`Their version ${conflict.theirVersion}`}
        bLabel="Your draft"
      />
      <div className="flex flex-wrap items-start gap-3">
        <Button type="button" variant="outline" size="sm" onClick={onUseTheirs}>
          Use their version
        </Button>
        <div className="space-y-0.5">
          <Button type="button" size="sm" onClick={onSaveMine} disabled={saving}>
            Save mine on top
          </Button>
          <p className="text-xs">replaces their changes</p>
        </div>
      </div>
    </div>
  )
}

interface BlockerLike {
  status: 'blocked' | 'idle'
  proceed?: () => void
  reset?: () => void
}

function UnsavedDialog({ blocker }: { blocker: BlockerLike }) {
  return (
    <AlertDialog open={blocker.status === 'blocked'} onOpenChange={(open) => !open && blocker.reset?.()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Discard unsaved changes?</AlertDialogTitle>
          <AlertDialogDescription>Your edit to this fragment hasn't been saved.</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={() => blocker.reset?.()}>Stay</AlertDialogCancel>
          <AlertDialogAction onClick={() => blocker.proceed?.()}>Discard</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function PreviewTab({ slug }: { slug: string }) {
  const profiles = useQuery(profilesQuery)
  const list = profiles.data ?? []
  const [choice, setChoice] = useState('')
  const items = useQueries({ queries: list.map((p) => profileItemsQuery(p.slug)) })

  // Default to the first profile whose own items include this fragment, else simply the first profile.
  const including = useMemo(() => {
    for (let i = 0; i < list.length; i++) {
      const data = items[i]?.data
      if (data?.items?.some((it) => it.kind === 'instruction_fragment' && it.ref_slug === slug && it.mode === 'include')) {
        return list[i].slug
      }
    }
    return list[0]?.slug ?? ''
  }, [list, items, slug])

  useEffect(() => {
    if (!choice) setChoice(including)
  }, [choice, including])

  if (profiles.isPending) return <p className="text-sm text-muted-foreground">Loading…</p>
  if (profiles.isError) return <ErrorMessage error={profiles.error} />
  if (list.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        No profiles yet.{' '}
        <Link to="/profiles" className="underline">
          Create a profile
        </Link>{' '}
        to preview this fragment.
      </p>
    )
  }
  const profile = list.find((p) => p.slug === choice) ?? list[0]
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end gap-3">
        <div className="space-y-1.5">
          <Label htmlFor="preview-profile">Profile</Label>
          <select
            id="preview-profile"
            className={selectClass}
            value={profile.slug}
            onChange={(e) => setChoice(e.target.value)}
          >
            {list.map((p) => (
              <option key={p.slug} value={p.slug}>
                {p.name} ({p.slug})
              </option>
            ))}
          </select>
        </div>
        <p className="pb-2 text-xs text-muted-foreground">The preview shows the saved state; unsaved edits aren't included.</p>
      </div>
      <PreviewCards profileSlug={profile.slug} targets={profile.targets ?? []} />
    </div>
  )
}

function PreviewCards({ profileSlug, targets }: { profileSlug: string; targets: string[] }) {
  const ordered = canonicalTargets(targets)
  return (
    <div className="space-y-4">
      {ordered.includes('agents') && <p className="text-sm text-muted-foreground">~/.agents: {agentsNote}</p>}
      {ordered
        .filter((t) => t !== 'agents')
        .map((target) => (
          <PreviewCard key={target} profileSlug={profileSlug} target={target} />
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
  const shown = isCodex ? codexBlock(content) : content
  const size = utf8Size(shown)
  const level = isCodex ? codexLevel(size) : 'ok'
  return (
    <Section
      title={
        <span className="flex flex-wrap items-center gap-2">
          {targetLabel(target)}
          {level === 'near' && (
            <Badge variant="outline" className="border-amber-500 text-amber-700 dark:text-amber-400">
              <TriangleAlert className="size-3" aria-hidden="true" /> near limit
            </Badge>
          )}
          {level === 'over' && (
            <Badge variant="destructive">
              <TriangleAlert className="size-3" aria-hidden="true" /> over limit
            </Badge>
          )}
        </span>
      }
      description={file ? <span className="font-mono text-xs">{file}</span> : null}
    >
      <div className="space-y-2">
        {level === 'near' && (
          <p role="alert" className="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:bg-amber-950 dark:text-amber-200">
            Close to Codex's 32 KiB limit ({formatBytes(size)} of 32 KiB). The limit also counts your own text in
            ~/.codex/AGENTS.md and project AGENTS.md files.
          </p>
        )}
        {level === 'over' && (
          <p role="alert" className="rounded-md bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950 dark:text-red-300">
            Over Codex's 32 KiB limit: the CLI won't write it.
          </p>
        )}
        <Editor label={`${targetLabel(target)} rendered instructions`} value={shown} readOnly markdown />
        <p className="text-xs text-muted-foreground">
          {formatBytes(size)} · Profile revision {render.data.revision} ·{' '}
          <span className="font-mono">{render.data.sha256.slice(0, 19)}…</span>
        </p>
      </div>
    </Section>
  )
}

/** The text of a version's body blob, fetched on demand. Throws if the bytes aren't UTF-8 text. */
async function loadVersionText(queryClient: QueryClient, sha256: string): Promise<string> {
  const data = await queryClient.fetchQuery(blobQuery(sha256))
  const text = decodeText(data)
  if (text === null) throw new Error('This version isn’t UTF-8 text')
  return text
}

/** One side of the compare view: the version's text once loaded, an error if the blob or its text can't be read. */
function VersionText({
  sha256,
  label,
  onText,
}: {
  sha256: string | undefined
  label: string
  onText: (text: string | null) => void
}) {
  const queryClient = useQueryClient()
  const [error, setError] = useState<unknown>(null)
  const onTextRef = useRef(onText)
  onTextRef.current = onText

  useEffect(() => {
    if (!sha256) return
    let cancelled = false
    setError(null)
    onTextRef.current(null)
    loadVersionText(queryClient, sha256).then(
      (t) => {
        if (!cancelled) onTextRef.current(t)
      },
      (err: unknown) => {
        if (!cancelled) setError(err)
      },
    )
    return () => {
      cancelled = true
    }
  }, [queryClient, sha256])

  if (!error) return null
  return (
    <div role="alert" className="text-sm text-red-700 dark:text-red-300">
      {label}: <ErrorMessage error={error} />
    </div>
  )
}

function HistoryTab({ slug, onLoad }: { slug: string; onLoad: (text: string, version: number) => void }) {
  const versions = useQuery(instructionVersionsQuery(slug))
  const list = versions.data ?? []
  const [from, setFrom] = useState<number | null>(null)
  const [to, setTo] = useState<number | null>(null)
  const [fromText, setFromText] = useState<string | null>(null)
  const [toText, setToText] = useState<string | null>(null)

  const latest = list[0]?.version ?? null
  const fromVersion = from ?? list[1]?.version ?? latest
  const toVersion = to ?? latest

  const fromV = list.find((v) => v.version === fromVersion)
  const toV = list.find((v) => v.version === toVersion)

  if (versions.isPending) return <p className="text-sm text-muted-foreground">Loading…</p>
  if (versions.isError) return <ErrorMessage error={versions.error} />
  if (list.length === 0) return <p className="text-sm text-muted-foreground">No versions yet.</p>

  return (
    <div className="space-y-4">
      <div className="overflow-x-auto rounded-xl border">
        <table className="w-full text-sm">
          <thead>
            <tr className="border-b text-left text-muted-foreground">
              <th className="p-2 font-medium">Version</th>
              <th className="p-2 font-medium">Note</th>
              <th className="p-2 font-medium">Date</th>
              <th className="p-2" />
            </tr>
          </thead>
          <tbody>
            {list.map((v) => (
              <HistoryRow key={v.id} version={v} isCurrent={v.version === latest} onLoad={onLoad} />
            ))}
          </tbody>
        </table>
      </div>

      <Section title="Compare">
        <div className="flex flex-wrap items-end gap-3">
          <div className="space-y-1.5">
            <Label htmlFor="compare-from">Compare</Label>
            <select
              id="compare-from"
              className={selectClass}
              value={fromVersion ?? ''}
              onChange={(e) => setFrom(Number(e.target.value))}
            >
              {list.map((v) => (
                <option key={v.id} value={v.version}>
                  v{v.version}
                </option>
              ))}
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="compare-to">with</Label>
            <select
              id="compare-to"
              className={selectClass}
              value={toVersion ?? ''}
              onChange={(e) => setTo(Number(e.target.value))}
            >
              {list.map((v) => (
                <option key={v.id} value={v.version}>
                  v{v.version}
                </option>
              ))}
            </select>
          </div>
        </div>
        <div className="mt-3 space-y-2">
          <VersionText sha256={fromV?.body_sha256} label={`Version ${fromVersion}`} onText={setFromText} />
          <VersionText sha256={toV?.body_sha256} label={`Version ${toVersion}`} onText={setToText} />
          {fromV && toV && fromText !== null && toText !== null && (
            <DiffView a={fromText} b={toText} aLabel={`Version ${fromVersion}`} bLabel={`Version ${toVersion}`} />
          )}
        </div>
      </Section>
    </div>
  )
}

function HistoryRow({
  version,
  isCurrent,
  onLoad,
}: {
  version: InstructionVersion
  isCurrent: boolean
  onLoad: (text: string, version: number) => void
}) {
  const queryClient = useQueryClient()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)

  // Fetch on click only: opening History doesn't download every version's body.
  const load = () => {
    setPending(true)
    setError(null)
    loadVersionText(queryClient, version.body_sha256).then(
      (text) => {
        setPending(false)
        onLoad(text, version.version)
      },
      (err: unknown) => {
        setPending(false)
        setError(err)
      },
    )
  }
  return (
    <>
      <tr className="border-b last:border-0">
        <td className="p-2 whitespace-nowrap">
          v{version.version}
          {isCurrent && (
            <Badge variant="secondary" className="ml-2">
              current
            </Badge>
          )}
        </td>
        <td className="p-2">{version.message || <span className="text-muted-foreground">—</span>}</td>
        <td className="p-2 whitespace-nowrap">{new Date(version.created_at).toLocaleString()}</td>
        <td className="p-2 text-right">
          <Button variant="outline" size="sm" onClick={load} disabled={pending}>
            {pending ? 'Loading…' : 'Load into editor'}
          </Button>
        </td>
      </tr>
      {error != null && (
        <tr>
          <td colSpan={4} className="p-2">
            <ErrorMessage error={error} />
          </td>
        </tr>
      )}
    </>
  )
}

function SettingsTab({
  slug,
  initialTitle,
  initialTargets,
  archived,
  announce,
}: {
  slug: string
  initialTitle: string
  initialTargets: string[] | null
  archived: boolean
  announce: (msg: string) => void
}) {
  const queryClient = useQueryClient()
  const stepUp = useStepUp()
  const [title, setTitle] = useState(initialTitle)
  const [targets, setTargets] = useState<string[] | null>(initialTargets)
  const [confirm, setConfirm] = useState<'archive' | 'restore' | null>(null)

  useEffect(() => {
    setTitle(initialTitle)
    setTargets(initialTargets)
  }, [initialTitle, initialTargets])

  // Send only what changed; normalise targets so null and [] both mean "all tools".
  const targetsKey = (t: string[] | null) => JSON.stringify([...(t ?? [])].sort())
  const titleChanged = title !== initialTitle
  const targetsChanged = targetsKey(targets) !== targetsKey(initialTargets)
  const changed = titleChanged || targetsChanged
  const patch: { title?: string; targets?: string[] } = {}
  if (titleChanged) patch.title = title
  if (targetsChanged) patch.targets = targets ?? []

  const save = useMutation({
    mutationFn: () => updateInstruction(slug, patch),
    onSuccess: async () => {
      announce('Saved')
      await invalidateLibrary(queryClient)
    },
  })

  const archive = useMutation({
    mutationFn: () => stepUp.run(() => archiveInstruction(slug)),
    onSuccess: async () => {
      setConfirm(null)
      announce('Archived')
      await invalidateLibrary(queryClient)
    },
  })

  const restore = useMutation({
    mutationFn: () => stepUp.run(() => unarchiveInstruction(slug)),
    onSuccess: async () => {
      setConfirm(null)
      announce('Restored')
      await invalidateLibrary(queryClient)
    },
  })

  const error =
    save.error ??
    (isCancelled(archive.error) ? null : archive.error) ??
    (isCancelled(restore.error) ? null : restore.error)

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
            <Label htmlFor="settings-title">Title</Label>
            <Input
              id="settings-title"
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              disabled={archived}
            />
            <p className="text-xs text-muted-foreground">
              Renames the fragment. The slug is its permanent ID: <span className="font-mono">{slug}</span>
            </p>
          </div>
          <TargetPicker value={targets} onChange={setTargets} allowAll />
          <ErrorMessage error={save.error} />
          <Button type="submit" disabled={archived || save.isPending || !changed}>
            {save.isPending ? 'Saving…' : 'Save'}
          </Button>
        </form>
      </Section>

      <Section title={archived ? 'Restore' : 'Archive'}>
        <p className="mb-3 text-sm text-muted-foreground">
          Archived fragments leave every profile's instructions; their versions stay.
        </p>
        <Button
          type="button"
          variant={archived ? 'outline' : 'destructive'}
          onClick={() => setConfirm(archived ? 'restore' : 'archive')}
        >
          {archived ? 'Restore' : 'Archive'}
        </Button>
        <ErrorMessage error={error} />
      </Section>

      <AlertDialog open={confirm !== null} onOpenChange={(open) => !open && setConfirm(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {confirm === 'archive' ? 'Archive this fragment?' : 'Restore this fragment?'}
            </AlertDialogTitle>
            <AlertDialogDescription>
              Archived fragments leave every profile's instructions; their versions stay.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel onClick={() => setConfirm(null)}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault()
                // Close the confirmation first: the step-up dialog (when the server asks for one) sits outside it.
                const action = confirm
                setConfirm(null)
                if (action === 'archive') archive.mutate()
                else restore.mutate()
              }}
            >
              {confirm === 'archive' ? 'Archive' : 'Restore'}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {stepUp.dialog}
    </div>
  )
}
