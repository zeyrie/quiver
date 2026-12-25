import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { createFileRoute, useBlocker } from '@tanstack/react-router'
import { File as FileIcon, FilePlus, History, Pencil, RotateCcw, Settings, Trash2 } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'

import { blobQuery, fetchBlob } from '@/api/blobs'
import { ApiError } from '@/api/client'
import {
  archiveSkill,
  invalidateSkills,
  pushSkillVersion,
  restoreSkillVersion,
  skillQuery,
  skillVersionsQuery,
  unarchiveSkill,
  updateSkillDescription,
  type SkillVersion,
  type Warning,
} from '@/api/skills'
import { DiffView } from '@/components/diff-view'
import { Editor } from '@/components/editor'
import { PageHeader, Section, selectClass } from '@/components/page'
import { useStatus } from '@/components/status'
import { isCancelled, useStepUp } from '@/components/step-up'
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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ErrorMessage } from '@/components/ui'
import { decodeText, formatBytes } from '@/lib/bytes'
import { useArrivalAnnouncement } from '@/lib/history-state'
import { problemHint } from '@/lib/problems'
import {
  addFile,
  checkPath,
  deletePath,
  draftFromTree,
  dumpDraft,
  fileText,
  isDirty,
  renamePath,
  setExecutable,
  setText,
  toPushFiles,
  withOriginal,
  type DraftFile,
} from '@/lib/skill-draft'
import { byteOrder, diffTrees, fileTree, parseTree, type DiffStatus, type TreeEntry, type TreeNode } from '@/lib/tree'
import { WarningList } from './new'

type Tab = 'files' | 'history' | 'settings'

interface DetailSearch {
  tab?: Tab
  file?: string
}

const tabs: Tab[] = ['files', 'history', 'settings']

export const Route = createFileRoute('/_app/skills/$slug')({
  validateSearch: (search: Record<string, unknown>): DetailSearch => {
    const out: DetailSearch = {}
    if (tabs.includes(search.tab as Tab)) out.tab = search.tab as Tab
    if (typeof search.file === 'string' && search.file !== '') out.file = search.file
    return out
  },
  component: SkillDetailPage,
})

/** The route changes only its params between skills, so the page keys its state (draft, selection, conflict) by slug. */
function SkillDetailPage() {
  const { slug } = Route.useParams()
  return <SkillDetail key={slug} slug={slug} />
}

interface Conflict {
  theirVersion: number
  theirTime: string
  theirTree: TreeEntry[]
}

interface Base {
  /** The tree the draft was made from. */
  entries: TreeEntry[]
  /** The version number the draft was made from. */
  version: number
}

/** Loads and parses the tree blob of a version, through the blob cache so it is fetched once. */
async function loadTree(queryClient: QueryClient, treeSha: string): Promise<TreeEntry[]> {
  return parseTree(await queryClient.fetchQuery(blobQuery(treeSha)))
}

/** The small type label shown for a binary file, guessed from its extension (the bytes decide it's binary). */
function binaryType(path: string): string {
  const name = path.toLowerCase()
  const ext = name.includes('.') ? name.slice(name.lastIndexOf('.') + 1) : ''
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'avif', 'svg'].includes(ext)) return 'image'
  if (ext === 'pdf') return 'PDF document'
  if (['zip', 'gz', 'tgz', 'tar', 'bz2', 'xz', '7z', 'rar'].includes(ext)) return 'archive'
  if (['mp3', 'wav', 'ogg', 'flac', 'm4a'].includes(ext)) return 'audio'
  if (['mp4', 'mov', 'webm', 'mkv', 'avi'].includes(ext)) return 'video'
  if (['woff', 'woff2', 'ttf', 'otf', 'eot'].includes(ext)) return 'font'
  return 'binary file'
}

function SkillDetail({ slug }: { slug: string }) {
  const search = Route.useSearch()
  const tab: Tab = search.tab ?? 'files'
  const navigate = Route.useNavigate()
  const queryClient = useQueryClient()
  const status = useStatus()
  const stepUp = useStepUp()
  const detail = useQuery(skillQuery(slug))
  useArrivalAnnouncement(status.announce)

  const skill = detail.data?.skill
  const current = detail.data?.current
  const archived = !!skill?.archived_at
  const origin = skill?.origin ?? 'own'
  const editable = origin === 'own' && !archived

  const [base, setBase] = useState<Base | null>(null)
  const [draft, setDraft] = useState<DraftFile[] | null>(null)
  const [note, setNote] = useState('')
  const [warnings, setWarnings] = useState<Warning[]>([])
  const [conflict, setConflict] = useState<Conflict | null>(null)
  const [conflictRefreshError, setConflictRefreshError] = useState<unknown>(null)
  const [confirmArchive, setConfirmArchive] = useState(false)
  // The version number to send on the next save; null means the current base. "Save mine on top" uses theirs.
  const [forceBase, setForceBase] = useState<number | null>(null)

  // Build the draft from the current version's tree the first time the skill loads; a later refetch (for example
  // after someone else saved) never overwrites what the user is editing.
  useEffect(() => {
    if (!current || base) return
    let cancelled = false
    loadTree(queryClient, current.tree_sha256).then(
      (entries) => {
        if (cancelled) return
        setBase((b) => b ?? { entries, version: current.version })
        setDraft((d) => d ?? draftFromTree(entries))
      },
      (err: unknown) => {
        if (!cancelled) setConflictRefreshError(err)
      },
    )
    return () => {
      cancelled = true
    }
  }, [current, base, queryClient])

  const dirty = !!draft && !!base && isDirty(draft, base.entries)

  const blocker = useBlocker({
    shouldBlockFn: ({ current: cur, next }) => dirty && cur.pathname !== next.pathname,
    enableBeforeUnload: () => dirty,
    withResolver: true,
  })

  /** Rebuilds the draft from a version's tree, dropping the conflict and the note. */
  const resetFrom = async (version: number, treeSha: string) => {
    const entries = await loadTree(queryClient, treeSha)
    setBase({ entries, version })
    setDraft(draftFromTree(entries))
    setNote('')
    setConflict(null)
    setForceBase(null)
    setConflictRefreshError(null)
  }

  const save = useMutation({
    mutationFn: async (baseVersion: number) => {
      if (!draft) throw new Error('Nothing to save.')
      // Every file goes out: unedited ones as their original bytes (loaded on demand), edited ones as their text.
      const files = await toPushFiles(await dumpDraft(draft, fetchBlob), fetchBlob)
      return pushSkillVersion(slug, { files, message: note, baseVersion })
    },
    onSuccess: async (res) => {
      setWarnings(res.warnings)
      setForceBase(null)
      status.announce(`Saved version ${res.version.version}`)
      await invalidateSkills(queryClient)
      const fresh = await detail.refetch()
      const data = fresh.data
      if (fresh.isError || !data) {
        setConflictRefreshError(fresh.error ?? new Error('The skill could not be reloaded after saving.'))
        return
      }
      try {
        await resetFrom(data.current.version, data.current.tree_sha256)
      } catch (err) {
        setConflictRefreshError(err)
      }
    },
    onError: async (err) => {
      if (!(err instanceof ApiError) || err.code !== 'stale_version') return
      // Keep my draft; fetch theirs so the conflict panel can list the changed files.
      setConflictRefreshError(null)
      try {
        const fresh = await detail.refetch()
        const data = fresh.data
        if (fresh.isError || !data) throw fresh.error ?? new Error('The current version could not be loaded.')
        setConflict({
          theirVersion: data.current.version,
          theirTime: data.current.created_at,
          theirTree: await loadTree(queryClient, data.current.tree_sha256),
        })
      } catch (refreshError) {
        setConflictRefreshError(refreshError)
      }
    },
  })

  const restore = useMutation({
    mutationFn: () => stepUp.run(() => unarchiveSkill(slug)),
    onSuccess: async () => {
      status.announce('Restored')
      await invalidateSkills(queryClient)
    },
  })

  const setTab = (value: string) =>
    void navigate({
      search: (prev: DetailSearch) => ({ ...prev, tab: value === 'files' ? undefined : (value as Tab) }),
      replace: true,
    })

  const setFile = (path: string | undefined) =>
    void navigate({ search: (prev: DetailSearch) => ({ ...prev, file: path }), replace: true })

  if (detail.isPending) {
    return (
      <div className="p-6 md:p-8">
        <p className="text-sm text-muted-foreground">Loading…</p>
      </div>
    )
  }
  if (!detail.data || !skill || !current || !draft || !base) {
    return (
      <div className="mx-auto max-w-4xl p-6 md:p-8">
        <ErrorMessage error={conflictRefreshError ?? detail.error ?? new Error('The skill could not be loaded.')} />
      </div>
    )
  }

  const saveError = save.error
  const saveCode = saveError instanceof ApiError ? saveError.code : undefined
  const hint = problemHint(saveCode)

  return (
    <div className="mx-auto max-w-6xl space-y-4 p-6 md:p-8">
      <PageHeader
        title={
          <span>
            <span className="font-mono">{skill.slug}</span>
            {archived && (
              <Badge variant="outline" className="ml-2 align-middle">
                Archived
              </Badge>
            )}
          </span>
        }
        description={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span>v{skill.current_version}</span>
            <span>Origin: {skill.origin}</span>
            {skill.description && <span className="max-w-xl">{skill.description}</span>}
          </span>
        }
        actions={
          archived ? (
            <Button type="button" variant="outline" onClick={() => restore.mutate()} disabled={restore.isPending}>
              <RotateCcw className="size-4" aria-hidden="true" />
              Restore
            </Button>
          ) : (
            <Button type="button" variant="destructive" onClick={() => setConfirmArchive(true)}>
              Archive
            </Button>
          )
        }
      />

      {archived && (
        <div className="rounded-md border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
          This skill is archived. It is left out of every manifest until it is restored.
        </div>
      )}
      {origin !== 'own' && (
        <div className="rounded-md border px-3 py-2 text-sm text-muted-foreground">
          This skill comes from <span className="font-medium">{skill.origin}</span> and is read-only here. Only skills you own
          can be edited in the console.
        </div>
      )}

      <ErrorMessage error={restore.error && !isCancelled(restore.error) ? restore.error : null} />
      <ErrorMessage error={conflictRefreshError} />
      {status.node}
      {stepUp.dialog}

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="files">
            <Pencil className="size-4" aria-hidden="true" />
            Files
          </TabsTrigger>
          <TabsTrigger value="history">
            <History className="size-4" aria-hidden="true" />
            History
          </TabsTrigger>
          <TabsTrigger value="settings">
            <Settings className="size-4" aria-hidden="true" />
            Settings
          </TabsTrigger>
        </TabsList>

        <TabsContent value="files" className="mt-4 space-y-3">
          {conflict && (
            <ConflictPanel
              conflict={conflict}
              base={base}
              draft={draft}
              onUseTheirs={() => {
                void (async () => {
                  try {
                    const fresh = await detail.refetch()
                    const data = fresh.data
                    if (fresh.isError || !data) throw fresh.error ?? new Error('The current version could not be loaded.')
                    await resetFrom(data.current.version, data.current.tree_sha256)
                    save.reset()
                    status.announce(`Loaded version ${data.current.version}.`)
                  } catch (err) {
                    setConflictRefreshError(err)
                  }
                })()
              }}
              onSaveMine={() => {
                const theirVersion = conflict.theirVersion
                setConflict(null)
                setForceBase(theirVersion)
                save.mutate(theirVersion)
              }}
              saving={save.isPending}
            />
          )}
          {!conflict && saveError && saveCode !== 'stale_version' && (
            <div
              role="alert"
              className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-red-700 dark:bg-red-950 dark:text-red-300"
            >
              {hint && <p className="font-medium">{hint}</p>}
              <p>{saveError instanceof Error ? saveError.message : 'Something went wrong. Try again.'}</p>
            </div>
          )}
          {warnings.length > 0 && <WarningList warnings={warnings} />}
          <FilesTab
            slug={slug}
            editable={editable}
            base={base}
            draft={draft}
            onDraft={setDraft}
            selected={search.file}
            onSelect={setFile}
            dirty={dirty}
            saving={save.isPending}
            note={note}
            onNote={setNote}
            onSave={() => {
              if (editable && dirty && !save.isPending) save.mutate(forceBase ?? base.version)
            }}
          />
        </TabsContent>

        <TabsContent value="history" className="mt-4">
          <HistoryTab
            slug={slug}
            editable={editable}
            dirty={dirty}
            onRestored={(version) => {
              void (async () => {
                try {
                  const fresh = await detail.refetch()
                  const data = fresh.data
                  if (fresh.isError || !data) throw fresh.error ?? new Error('The skill could not be reloaded after restoring.')
                  await resetFrom(data.current.version, data.current.tree_sha256)
                  status.announce(`Restored version ${version}`)
                } catch (err) {
                  setConflictRefreshError(err)
                }
              })()
            }}
          />
        </TabsContent>

        <TabsContent value="settings" className="mt-4">
          <SettingsTab
            slug={slug}
            description={skill.description}
            origin={skill.origin}
            created={skill.created_at}
            frontmatter={current.frontmatter}
            warnings={warnings}
            editable={editable}
            archived={archived}
            onArchive={() => setConfirmArchive(true)}
            onRestore={() => restore.mutate()}
          />
        </TabsContent>
      </Tabs>

      <AlertDialog open={confirmArchive} onOpenChange={setConfirmArchive}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Archive this skill?</AlertDialogTitle>
            <AlertDialogDescription>Archived skills leave every manifest; their versions stay.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel onClick={() => setConfirmArchive(false)}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault()
                setConfirmArchive(false)
                void stepUp
                  .run(() => archiveSkill(slug))
                  .then(async () => {
                    status.announce('Archived')
                    await invalidateSkills(queryClient)
                  })
                  .catch((err: unknown) => {
                    if (!isCancelled(err)) setConflictRefreshError(err)
                  })
              }}
            >
              Archive
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <UnsavedDialog blocker={blocker} />
    </div>
  )
}

function UnsavedDialog({ blocker }: { blocker: { status: 'blocked' | 'idle'; proceed?: () => void; reset?: () => void } }) {
  return (
    <AlertDialog open={blocker.status === 'blocked'} onOpenChange={(open) => !open && blocker.reset?.()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Discard unsaved changes?</AlertDialogTitle>
          <AlertDialogDescription>Your edits to this skill haven't been saved as a new version.</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={() => blocker.reset?.()}>Stay</AlertDialogCancel>
          <AlertDialogAction onClick={() => blocker.proceed?.()}>Discard</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

const STATUS_LABEL: Record<DiffStatus, string> = {
  added: 'added',
  removed: 'removed',
  changed: 'changed',
  mode: 'mode changed',
  same: 'same',
}

function isEdited(f: DraftFile, b: TreeEntry | undefined): boolean {
  if (!b) return true
  if (f.text !== undefined) {
    const original = f.original ? decodeText(f.original) : null
    if (original === null || original !== f.text) return true
  }
  return f.blob !== undefined && f.blob !== b.blob
}

function ConflictPanel({
  conflict,
  base,
  draft,
  onUseTheirs,
  onSaveMine,
  saving,
}: {
  conflict: Conflict
  base: Base
  draft: DraftFile[]
  onUseTheirs: () => void
  onSaveMine: () => void
  saving: boolean
}) {
  const theirs = useMemo(
    () =>
      diffTrees(base.entries, conflict.theirTree)
        .filter((d) => d.status !== 'same')
        .map((d) => ({ path: d.path, status: d.status })),
    [base.entries, conflict.theirTree],
  )
  const mine = useMemo(() => {
    const baseByPath = new Map(base.entries.map((e) => [e.path, e]))
    const draftByPath = new Map(draft.map((f) => [f.path, f]))
    const paths = [...new Set([...baseByPath.keys(), ...draftByPath.keys()])].sort(byteOrder)
    const out: { path: string; status: DiffStatus }[] = []
    for (const path of paths) {
      const b = baseByPath.get(path)
      const f = draftByPath.get(path)
      if (!b && f) out.push({ path, status: 'added' })
      else if (b && !f) out.push({ path, status: 'removed' })
      else if (b && f) {
        if (isEdited(f, b)) out.push({ path, status: 'changed' })
        else if (f.mode !== b.mode) out.push({ path, status: 'mode' })
      }
    }
    return out
  }, [base.entries, draft])

  return (
    <div
      role="alert"
      className="space-y-3 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200"
    >
      <p>
        Someone else saved version {conflict.theirVersion} of this skill (at{' '}
        <time dateTime={conflict.theirTime}>{new Date(conflict.theirTime).toLocaleString()}</time>) while you were
        editing. Your draft is still here.
      </p>
      <div className="grid gap-3 md:grid-cols-2">
        <div>
          <h3 className="font-medium">Their changes (version {conflict.theirVersion})</h3>
          <DiffList items={theirs} />
        </div>
        <div>
          <h3 className="font-medium">Your draft</h3>
          <DiffList items={mine} />
        </div>
      </div>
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

function DiffList({ items }: { items: { path: string; status: DiffStatus }[] }) {
  if (items.length === 0) return <p className="text-xs opacity-80">No changes.</p>
  return (
    <ul className="mt-1 space-y-0.5">
      {items.map((d) => (
        <li key={d.path} className="flex items-center gap-2 font-mono text-xs">
          <span className="truncate">{d.path}</span>
          <Badge variant="outline">{STATUS_LABEL[d.status]}</Badge>
        </li>
      ))}
    </ul>
  )
}

/** The default selection: SKILL.md if it is in the draft, else the first file in tree order. */
function defaultSelection(draft: DraftFile[]): string | undefined {
  if (draft.some((f) => f.path === 'SKILL.md')) return 'SKILL.md'
  return draft
    .map((f) => f.path)
    .sort(byteOrder)
    .at(0)
}

function FilesTab({
  slug,
  editable,
  base,
  draft,
  onDraft,
  selected,
  onSelect,
  dirty,
  saving,
  note,
  onNote,
  onSave,
}: {
  slug: string
  editable: boolean
  base: Base
  draft: DraftFile[]
  onDraft: (draft: DraftFile[]) => void
  selected: string | undefined
  onSelect: (path: string | undefined) => void
  dirty: boolean
  saving: boolean
  note: string
  onNote: (note: string) => void
  onSave: () => void
}) {
  const selectedFile = selected ? draft.find((f) => f.path === selected) : undefined
  // Fall back to the default when the ?file path isn't in the draft.
  const activePath = selectedFile ? selected : defaultSelection(draft)
  const active = activePath ? draft.find((f) => f.path === activePath) : undefined

  const [closed, setClosed] = useState<Set<string>>(new Set())
  const tree = useMemo(() => fileTree(draft), [draft])

  const baseByPath = useMemo(() => new Map(base.entries.map((e) => [e.path, e])), [base.entries])
  const marker = (f: DraftFile): ('new' | 'edited' | 'executable')[] => {
    const out: ('new' | 'edited' | 'executable')[] = []
    if (!baseByPath.has(f.path)) out.push('new')
    else if (isEdited(f, baseByPath.get(f.path))) out.push('edited')
    if (f.mode === '0755') out.push('executable')
    return out
  }

  const [dialog, setDialog] = useState<'new' | 'rename' | 'delete' | null>(null)
  const [pathInput, setPathInput] = useState('')
  const [pathError, setPathError] = useState<string | null>(null)

  const openNew = () => {
    setPathInput('')
    setPathError(null)
    setDialog('new')
  }
  const openRename = () => {
    if (!active) return
    setPathInput(active.path)
    setPathError(null)
    setDialog('rename')
  }

  const confirmNew = () => {
    const problem = checkPath(pathInput, draft.map((f) => f.path))
    if (problem) {
      setPathError(problem)
      return
    }
    onDraft(addFile(draft, pathInput, ''))
    onSelect(pathInput)
    setDialog(null)
  }
  const confirmRename = () => {
    if (!active) return
    const to = pathInput
    if (to === active.path) {
      setDialog(null)
      return
    }
    const problem = checkPath(
      to,
      draft.map((f) => f.path).filter((p) => p !== active.path),
    )
    if (problem) {
      setPathError(problem)
      return
    }
    onDraft(renamePath(draft, active.path, to))
    onSelect(to)
    setDialog(null)
  }
  const confirmDelete = () => {
    if (!active) return
    onDraft(deletePath(draft, active.path))
    onSelect(undefined)
    setDialog(null)
  }

  return (
    <div className="space-y-3">
      <div className="grid gap-4 md:grid-cols-[16rem_1fr]">
        <div className="space-y-2">
          <TreeView
            nodes={tree}
            activePath={activePath}
            isOpen={(path) => !closed.has(path)}
            onToggle={(path) =>
              setClosed((prev) => {
                const next = new Set(prev)
                if (next.has(path)) next.delete(path)
                else next.add(path)
                return next
              })
            }
            onSelect={(path) => onSelect(path)}
            marker={(path) => {
              const f = draft.find((x) => x.path === path)
              return f ? marker(f) : []
            }}
          />
        </div>
        <div className="min-w-0 space-y-3">
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" variant="outline" size="sm" onClick={openNew} disabled={!editable}>
              <FilePlus className="size-4" aria-hidden="true" />
              New file
            </Button>
            <Button type="button" variant="outline" size="sm" onClick={openRename} disabled={!editable || !active}>
              Rename
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setDialog('delete')}
              disabled={!editable || !active}
            >
              <Trash2 className="size-4" aria-hidden="true" />
              Delete
            </Button>
            {active && (
              <label className="inline-flex items-center gap-1.5 text-sm">
                <input
                  type="checkbox"
                  checked={active.mode === '0755'}
                  disabled={!editable}
                  onChange={(e) => onDraft(setExecutable(draft, active.path, e.target.checked))}
                />
                Executable (0755)
              </label>
            )}
          </div>

          {active ? (
            <FileView
              key={active.path}
              slug={slug}
              file={active}
              editable={editable}
              onChange={(text) => onDraft(setText(draft, active.path, text))}
              onOriginal={(bytes) => onDraft(withOriginal(draft, active.path, bytes))}
              onSave={onSave}
            />
          ) : (
            <p className="text-sm text-muted-foreground">No file selected.</p>
          )}
        </div>
      </div>

      <div className="flex flex-wrap items-end gap-3 border-t pt-3">
        <div className="min-w-48 flex-1 space-y-1.5">
          <Label htmlFor="skill-note">Note (optional)</Label>
          <Input
            id="skill-note"
            value={note}
            onChange={(e) => onNote(e.target.value)}
            placeholder="What changed in this version"
            disabled={!editable}
          />
        </div>
        <Button type="button" onClick={onSave} disabled={!editable || !dirty || saving}>
          {saving ? 'Saving…' : 'Save new version'}
        </Button>
        {dirty && (
          <span className="pb-2 text-sm text-amber-700 dark:text-amber-400" aria-live="polite">
            Unsaved changes
          </span>
        )}
      </div>

      <PathDialog
        open={dialog === 'new'}
        title="New file"
        description="Path inside the skill, such as notes.md or scripts/run.sh."
        confirmLabel="Add"
        value={pathInput}
        error={pathError}
        onValue={setPathInput}
        onConfirm={confirmNew}
        onCancel={() => setDialog(null)}
      />
      <PathDialog
        open={dialog === 'rename'}
        title="Rename file"
        description="The new path inside the skill."
        confirmLabel="Rename"
        value={pathInput}
        error={pathError}
        onValue={setPathInput}
        onConfirm={confirmRename}
        onCancel={() => setDialog(null)}
      />
      <AlertDialog open={dialog === 'delete'} onOpenChange={(open) => !open && setDialog(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete {active?.path}?</AlertDialogTitle>
            <AlertDialogDescription>
              The file is left out of the next version. Nothing is deleted on the server until you save.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel onClick={() => setDialog(null)}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault()
                confirmDelete()
              }}
            >
              Delete
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}

function PathDialog({
  open,
  title,
  description,
  confirmLabel,
  value,
  error,
  onValue,
  onConfirm,
  onCancel,
}: {
  open: boolean
  title: string
  description: string
  confirmLabel: string
  value: string
  error: string | null
  onValue: (v: string) => void
  onConfirm: () => void
  onCancel: () => void
}) {
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onCancel()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-3"
          onSubmit={(e) => {
            e.preventDefault()
            onConfirm()
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="skill-path">Path</Label>
            <Input
              id="skill-path"
              value={value}
              onChange={(e) => onValue(e.target.value)}
              className="font-mono"
              autoFocus
            />
          </div>
          {error && (
            <p role="alert" className="text-sm text-red-700 dark:text-red-300">
              {error}
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
            <Button type="submit">{confirmLabel}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function TreeView({
  nodes,
  activePath,
  isOpen,
  onToggle,
  onSelect,
  marker,
  depth = 0,
}: {
  nodes: TreeNode[]
  activePath: string | undefined
  isOpen: (path: string) => boolean
  onToggle: (path: string) => void
  onSelect: (path: string) => void
  marker: (path: string) => ('new' | 'edited' | 'executable')[]
  depth?: number
}) {
  return (
    <ul className={depth === 0 ? 'space-y-0.5 text-sm' : 'space-y-0.5 pl-3 text-sm'}>
      {nodes.map((node) =>
        node.folder ? (
          <li key={node.path}>
            <button
              type="button"
              className="flex w-full items-center gap-1 rounded px-1 py-0.5 text-left font-mono text-xs hover:bg-accent"
              aria-expanded={isOpen(node.path)}
              onClick={() => onToggle(node.path)}
            >
              <span aria-hidden="true">{isOpen(node.path) ? '▾' : '▸'}</span>
              {node.name}/
            </button>
            {isOpen(node.path) && node.children && (
              <TreeView
                nodes={node.children}
                activePath={activePath}
                isOpen={isOpen}
                onToggle={onToggle}
                onSelect={onSelect}
                marker={marker}
                depth={depth + 1}
              />
            )}
          </li>
        ) : (
          <li key={node.path}>
            <button
              type="button"
              aria-current={activePath === node.path ? 'true' : undefined}
              className="flex w-full items-center gap-1 rounded px-1 py-0.5 text-left font-mono text-xs hover:bg-accent aria-[current=true]:bg-accent aria-[current=true]:font-medium"
              onClick={() => onSelect(node.path)}
            >
              <FileIcon className="size-3" aria-hidden="true" />
              <span className="truncate">{node.name}</span>
              <span className="ml-auto flex shrink-0 items-center gap-1">
                {marker(node.path).map((m) => (
                  <span
                    key={m}
                    role="img"
                    aria-label={m}
                    title={m}
                    className={
                      m === 'executable'
                        ? 'inline-block size-2 rotate-45 bg-sky-500'
                        : m === 'new'
                          ? 'inline-block size-2 rounded-full bg-emerald-500'
                          : 'inline-block size-2 rounded-full bg-amber-500'
                    }
                  />
                ))}
              </span>
            </button>
          </li>
        ),
      )}
    </ul>
  )
}

/**
 * The bytes of the selected file: loaded on demand, decoded when text, and marked binary when they aren't text.
 * The effect fetches every time it runs (the blob query cache makes repeats free); only the cancellation flag
 * stops a stale result, so React's StrictMode double run still delivers the bytes.
 */
function useOriginal(file: DraftFile, onOriginal: (bytes: Uint8Array) => void): { pending: boolean; error: unknown } {
  const queryClient = useQueryClient()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const onOriginalRef = useRef(onOriginal)
  onOriginalRef.current = onOriginal
  const blob = file.blob
  const haveOriginal = !!file.original

  useEffect(() => {
    if (!blob || haveOriginal) return
    let cancelled = false
    setPending(true)
    setError(null)
    queryClient.fetchQuery(blobQuery(blob)).then(
      (bytes) => {
        if (!cancelled) {
          setPending(false)
          onOriginalRef.current(bytes)
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setPending(false)
          setError(err)
        }
      },
    )
    return () => {
      cancelled = true
    }
  }, [blob, haveOriginal, queryClient])

  if (!blob || haveOriginal) return { pending: false, error: null }
  return { pending, error }
}

function FileView({
  slug,
  file,
  editable,
  onChange,
  onOriginal,
  onSave,
}: {
  slug: string
  file: DraftFile
  editable: boolean
  onChange: (text: string) => void
  onOriginal: (bytes: Uint8Array) => void
  onSave: () => void
}) {
  const { pending, error } = useOriginal(file, onOriginal)
  if (error) return <ErrorMessage error={error} />
  if (file.binary) {
    const size = file.original?.length ?? 0
    return (
      <p className="rounded-md border px-3 py-2 text-sm text-muted-foreground">
        Binary file · {formatBytes(size)} · {binaryType(file.path)} · not editable here
      </p>
    )
  }
  if (pending || (file.blob !== undefined && file.binary === undefined)) {
    return <p className="text-sm text-muted-foreground">Loading…</p>
  }
  const text = fileText(file)
  if (text === null) return <p className="text-sm text-muted-foreground">This file can’t be read as text.</p>
  return (
    <Editor
      key={`${slug}:${file.path}`}
      value={text}
      onChange={onChange}
      label={`${file.path} contents`}
      markdown={file.path.endsWith('.md')}
      readOnly={!editable || !!file.binary}
      onSave={() => {
        if (editable) onSave()
      }}
    />
  )
}

function HistoryTab({
  slug,
  editable,
  dirty,
  onRestored,
}: {
  slug: string
  editable: boolean
  /** The Files tab has unsaved changes that a restore would discard. */
  dirty: boolean
  onRestored: (version: number) => void
}) {
  const versions = useQuery(skillVersionsQuery(slug))
  const list = versions.data ?? []
  const latest = list[0]?.version ?? null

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
              <th className="p-2 font-medium">From</th>
              <th className="p-2 font-medium">Date</th>
              <th className="p-2" />
            </tr>
          </thead>
          <tbody>
            {list.map((v) => (
              <HistoryRow
                key={v.id}
                slug={slug}
                version={v}
                isCurrent={v.version === latest}
                editable={editable}
                dirty={dirty}
                onRestored={onRestored}
              />
            ))}
          </tbody>
        </table>
      </div>
      <CompareVersions versions={list} />
    </div>
  )
}

function HistoryRow({
  slug,
  version,
  isCurrent,
  editable,
  dirty,
  onRestored,
}: {
  slug: string
  version: SkillVersion
  isCurrent: boolean
  editable: boolean
  dirty: boolean
  onRestored: (version: number) => void
}) {
  const queryClient = useQueryClient()
  const [confirm, setConfirm] = useState(false)
  const restore = useMutation({
    mutationFn: () => restoreSkillVersion(slug, version.version, `Restore version ${version.version}`),
    onSuccess: async () => {
      setConfirm(false)
      await invalidateSkills(queryClient)
      onRestored(version.version)
    },
  })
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
        <td className="p-2">{version.created_from}</td>
        <td className="p-2 whitespace-nowrap">{new Date(version.created_at).toLocaleString()}</td>
        <td className="p-2 text-right">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!editable || isCurrent || restore.isPending}
            onClick={() => setConfirm(true)}
          >
            Restore
          </Button>
        </td>
      </tr>
      <tr>
        <td colSpan={5} className="p-0">
          <ErrorMessage error={restore.error} />
        </td>
      </tr>
      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Restore version {version.version}?</AlertDialogTitle>
            <AlertDialogDescription>
              This creates a new version pointing at version {version.version}&rsquo;s files and makes it current.
              {dirty && ' Your unsaved changes in the Files tab will be discarded.'}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel onClick={() => setConfirm(false)}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault()
                setConfirm(false)
                restore.mutate()
              }}
            >
              Restore
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}

/**
 * Compare two versions' trees: a diff list. Picking a changed file loads its two blobs: a text file opens a
 * DiffView of them, a binary one says so ("binary, sizes A → B"), and a mode change shows "0644 → 0755".
 */
function CompareVersions({ versions }: { versions: SkillVersion[] }) {
  const queryClient = useQueryClient()
  const [from, setFrom] = useState<number | null>(null)
  const [to, setTo] = useState<number | null>(null)
  const [trees, setTrees] = useState<{ key: string; a: TreeEntry[]; b: TreeEntry[] } | null>(null)
  const [loadError, setLoadError] = useState<unknown>(null)
  const [openFile, setOpenFile] = useState<{ key: string; path: string } | null>(null)
  // Keyed by the pair of trees and the path: a different comparison loads its own blobs.
  const [texts, setTexts] = useState<Record<string, { a: string; b: string }>>({})
  const [binaries, setBinaries] = useState<Record<string, [number, number]>>({})
  const [textError, setTextError] = useState<{ key: string; error: unknown } | null>(null)

  const latest = versions[0]?.version ?? null
  const fromVersion = from ?? versions[1]?.version ?? latest
  const toVersion = to ?? latest
  const fromV = versions.find((v) => v.version === fromVersion)
  const toV = versions.find((v) => v.version === toVersion)
  const key = `${fromV?.tree_sha256 ?? ''}|${toV?.tree_sha256 ?? ''}`

  useEffect(() => {
    if (!fromV || !toV || fromV.version === toV.version) {
      setTrees(null)
      return
    }
    let cancelled = false
    setLoadError(null)
    setTrees(null)
    setOpenFile(null)
    setTextError(null)
    Promise.all([loadTree(queryClient, fromV.tree_sha256), loadTree(queryClient, toV.tree_sha256)]).then(
      ([a, b]) => {
        if (!cancelled) setTrees({ key, a, b })
      },
      (err: unknown) => {
        if (!cancelled) setLoadError(err)
      },
    )
    return () => {
      cancelled = true
    }
  }, [fromV, toV, queryClient, key])

  const active = trees && trees.key === key ? trees : null
  const fileKey = openFile && openFile.key === key ? openFile.path : null

  // Fetch the two blobs of the picked file when it is picked.
  useEffect(() => {
    if (!fileKey || !active) return
    const a = active.a.find((e) => e.path === fileKey)
    const b = active.b.find((e) => e.path === fileKey)
    if (!a || !b || a.blob === b.blob) return
    const id = `${key}|${fileKey}`
    if (texts[id] || binaries[id]) return
    let cancelled = false
    setTextError(null)
    Promise.all([queryClient.fetchQuery(blobQuery(a.blob)), queryClient.fetchQuery(blobQuery(b.blob))]).then(
      ([abytes, bbytes]) => {
        if (cancelled) return
        const at = decodeText(abytes)
        const bt = decodeText(bbytes)
        if (at !== null && bt !== null) setTexts((t) => ({ ...t, [id]: { a: at, b: bt } }))
        else setBinaries((s) => ({ ...s, [id]: [abytes.length, bbytes.length] }))
      },
      (err: unknown) => {
        if (!cancelled) setTextError({ key: id, error: err })
      },
    )
    return () => {
      cancelled = true
    }
  }, [fileKey, active, queryClient, key, texts, binaries])

  const diffs = active ? diffTrees(active.a, active.b).filter((d) => d.status !== 'same') : []
  const a = fileKey && active ? active.a.find((e) => e.path === fileKey) : undefined
  const b = fileKey && active ? active.b.find((e) => e.path === fileKey) : undefined
  const id = fileKey ? `${key}|${fileKey}` : ''
  const loaded = texts[id]
  const binary = binaries[id]
  const error = textError && textError.key === id ? textError.error : null

  return (
    <Section title="Compare">
      <div className="flex flex-wrap items-end gap-3">
        <div className="space-y-1.5">
          <Label htmlFor="skill-compare-from">Compare</Label>
          <select
            id="skill-compare-from"
            className={selectClass}
            value={fromVersion ?? ''}
            onChange={(e) => setFrom(Number(e.target.value))}
          >
            {versions.map((v) => (
              <option key={v.id} value={v.version}>
                v{v.version}
              </option>
            ))}
          </select>
        </div>
        <div className="space-y-1.5">
          <Label htmlFor="skill-compare-to">with</Label>
          <select
            id="skill-compare-to"
            className={selectClass}
            value={toVersion ?? ''}
            onChange={(e) => setTo(Number(e.target.value))}
          >
            {versions.map((v) => (
              <option key={v.id} value={v.version}>
                v{v.version}
              </option>
            ))}
          </select>
        </div>
      </div>
      <div className="mt-3 space-y-2">
        <ErrorMessage error={loadError} />
        {fromV && toV && fromV.version === toV.version && (
          <p className="text-sm text-muted-foreground">Pick two different versions to compare.</p>
        )}
        {active && (
          <>
            {diffs.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                No differences between v{fromVersion} and v{toVersion}.
              </p>
            ) : (
              <div className="overflow-x-auto rounded-md border">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="border-b text-left text-muted-foreground">
                      <th className="p-2 font-medium">Path</th>
                      <th className="p-2 font-medium">Change</th>
                      <th className="p-2" />
                    </tr>
                  </thead>
                  <tbody>
                    {diffs.map((d) => (
                      <tr key={d.path} className="border-b last:border-0">
                        <td className="p-2 font-mono text-xs">{d.path}</td>
                        <td className="p-2">
                          <Badge variant="outline">{STATUS_LABEL[d.status]}</Badge>
                          {d.status === 'mode' && d.a && d.b && (
                            <span className="ml-2 font-mono text-xs">
                              {d.a.mode} → {d.b.mode}
                            </span>
                          )}
                        </td>
                        <td className="p-2 text-right">
                          {d.status === 'changed' || d.status === 'mode' ? (
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              onClick={() => {
                                setOpenFile({ key, path: d.path })
                                setTextError(null)
                              }}
                            >
                              Show diff
                            </Button>
                          ) : null}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            <ErrorMessage error={error} />
            {fileKey && a && b && loaded && (
              <DiffView
                a={loaded.a}
                b={loaded.b}
                aLabel={`${fileKey} in v${fromVersion}`}
                bLabel={`${fileKey} in v${toVersion}`}
              />
            )}
            {fileKey && a && b && binary && (
              <p className="text-sm text-muted-foreground">
                {fileKey}: binary, sizes {formatBytes(binary[0])} → {formatBytes(binary[1])}
              </p>
            )}
            {fileKey && a && b && !loaded && !binary && !error && a.blob !== b.blob && (
              <p className="text-sm text-muted-foreground">Loading…</p>
            )}
          </>
        )}
      </div>
    </Section>
  )
}

function SettingsTab({
  slug,
  description,
  origin,
  created,
  frontmatter,
  warnings,
  editable,
  archived,
  onArchive,
  onRestore,
}: {
  slug: string
  description: string
  origin: string
  created: string
  frontmatter: Record<string, unknown>
  warnings: Warning[]
  editable: boolean
  archived: boolean
  onArchive: () => void
  onRestore: () => void
}) {
  const queryClient = useQueryClient()
  const [value, setValue] = useState(description)
  const [saved, setSaved] = useState(false)
  useEffect(() => setValue(description), [description])
  const changed = value !== description
  const save = useMutation({
    mutationFn: () => updateSkillDescription(slug, value),
    onSuccess: async () => {
      setSaved(true)
      await invalidateSkills(queryClient)
    },
  })

  return (
    <div className="space-y-4">
      <Section title="Listing description">
        <form
          className="space-y-3"
          onSubmit={(e) => {
            e.preventDefault()
            save.mutate()
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="skill-listing-description">Listing description (doesn't change SKILL.md)</Label>
            <Input
              id="skill-listing-description"
              value={value}
              onChange={(e) => {
                setValue(e.target.value)
                setSaved(false)
              }}
              disabled={!editable}
            />
          </div>
          <ErrorMessage error={save.error} />
          <div className="flex items-center gap-3">
            <Button type="submit" disabled={!editable || !changed || save.isPending}>
              {save.isPending ? 'Saving…' : 'Save'}
            </Button>
            {saved && <span className="text-sm text-muted-foreground">Saved</span>}
          </div>
        </form>
      </Section>

      <Section title="Frontmatter" description="As the server parsed SKILL.md’s YAML frontmatter.">
        <pre className="overflow-x-auto rounded-md border bg-muted/40 p-3 text-xs">{JSON.stringify(frontmatter, null, 2)}</pre>
        {warnings.length > 0 && (
          <div className="mt-3">
            <WarningList warnings={warnings} />
          </div>
        )}
      </Section>

      <Section title="Origin">
        <dl className="grid grid-cols-[8rem_1fr] gap-y-1 text-sm">
          <dt className="text-muted-foreground">Origin</dt>
          <dd>{origin}</dd>
          <dt className="text-muted-foreground">Created</dt>
          <dd>{new Date(created).toLocaleString()}</dd>
        </dl>
      </Section>

      <Section title={archived ? 'Restore' : 'Archive'}>
        <p className="mb-3 text-sm text-muted-foreground">
          {archived
            ? 'Restoring puts the skill back into every manifest that includes it.'
            : 'Archived skills leave every manifest; their versions stay.'}
        </p>
        <Button type="button" variant={archived ? 'outline' : 'destructive'} onClick={archived ? onRestore : onArchive}>
          {archived ? 'Restore' : 'Archive'}
        </Button>
      </Section>
    </div>
  )
}
