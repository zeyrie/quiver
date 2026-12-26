import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'

import { createSkillFromFiles, createSkillFromTarGz, invalidateSkills, type SkillFile, type Warning } from '@/api/skills'
import { ApiError } from '@/api/client'
import { PageHeader } from '@/components/page'
import { useStatus } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ErrorMessage } from '@/components/ui'
import { toBase64 } from '@/lib/bytes'
import { problemHint } from '@/lib/problems'
import { filesFromFolder, includedFiles, slugFromName, type UploadFile } from '@/lib/upload'

export const Route = createFileRoute('/_app/skills/new')({
  component: NewSkill,
})

type Source = 'folder' | 'archive'
type Mode = '0644' | '0755'

interface Pushed {
  slug: string
  warnings: Warning[]
}

const SLUG_RE = /^[a-z0-9]+(-[a-z0-9]+)*$/

function NewSkill() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const status = useStatus()
  const [source, setSource] = useState<Source>('folder')
  const [slug, setSlug] = useState('')
  const [note, setNote] = useState('')
  const [folder, setFolder] = useState<UploadFile[] | null>(null)
  const [archive, setArchive] = useState<File | null>(null)
  const [modes, setModes] = useState<Record<string, Mode>>({})
  const [localError, setLocalError] = useState<Error | null>(null)
  const [pushed, setPushed] = useState<Pushed | null>(null)

  const create = useMutation({
    mutationFn: async () => {
      if (source === 'archive') {
        if (!archive) throw new Error('Choose a .tar.gz file first.')
        return createSkillFromTarGz({ slug, tarGz: new Uint8Array(await archive.arrayBuffer()), message: note })
      }
      if (!folder) throw new Error('Choose a folder first.')
      // Ignored files (.DS_Store, __MACOSX/) weren't read when the folder was chosen; one the user included is
      // read now.
      const files: SkillFile[] = (await includedFiles(folder)).map((f) => ({
        path: f.path,
        content_base64: toBase64(f.bytes),
        mode: modes[f.path] ?? '0644',
      }))
      if (files.length === 0) throw new Error('Include at least one file.')
      return createSkillFromFiles({ slug, files, message: note })
    },
    onSuccess: async (res) => {
      await invalidateSkills(queryClient)
      if (res.warnings.length > 0) {
        // Stay so the warnings can be read; the link opens the new skill.
        setPushed({ slug: res.skill.slug, warnings: res.warnings })
        return
      }
      await navigate({ to: '/skills/$slug', params: { slug: res.skill.slug }, state: { announce: 'Created' } })
    },
  })

  const onFolder = async (list: FileList | null) => {
    if (!list || list.length === 0) return
    try {
      const read = await filesFromFolder(list)
      setFolder(read.files)
      if (!slug && read.folderName) setSlug(slugFromName(read.folderName))
    } catch (err) {
      setLocalError(err instanceof Error ? err : new Error('The folder could not be read.'))
    }
  }

  const onArchive = (file: File | null) => {
    setArchive(file)
    if (file && !slug) setSlug(slugFromName(file.name))
  }

  const hint = create.error instanceof ApiError ? problemHint(create.error.code) : null

  return (
    <div className="mx-auto max-w-4xl space-y-4 p-6 md:p-8">
      <PageHeader
        title="New skill"
        description="Upload a skill folder or a .tar.gz archive. SKILL.md is stored exactly as uploaded."
      />
      {status.node}

      {pushed && (
        <div className="space-y-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
          <p>
            Created <span className="font-mono">{pushed.slug}</span>, version 1.{' '}
            <Link to="/skills/$slug" params={{ slug: pushed.slug }} className="underline">
              Open skill
            </Link>
          </p>
          <WarningList warnings={pushed.warnings} />
        </div>
      )}

      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          setLocalError(null)
          setPushed(null)
          if (!SLUG_RE.test(slug) || slug.length > 64) {
            setLocalError(new Error('Use lowercase letters, digits and single hyphens, at most 64 characters.'))
            return
          }
          create.mutate()
        }}
      >
        <Tabs value={source} onValueChange={(v) => setSource(v as Source)}>
          <TabsList>
            <TabsTrigger value="folder">Upload a folder</TabsTrigger>
            <TabsTrigger value="archive">Upload a .tar.gz</TabsTrigger>
          </TabsList>
        </Tabs>

        {source === 'folder' ? (
          <div className="space-y-2">
            <Label htmlFor="skill-folder">Folder</Label>
            <input
              id="skill-folder"
              type="file"
              multiple
              {...{ webkitdirectory: '' }}
              className="block text-sm"
              onChange={(e) => void onFolder(e.target.files)}
            />
            <p className="text-xs text-muted-foreground">
              Every file is listed; .DS_Store and __MACOSX entries start unchecked. Browsers can’t read executable bits,
              so files start 0644: set them to executable after creating.
            </p>
            {folder && (
              <div className="overflow-x-auto rounded-md border">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="border-b text-left text-muted-foreground">
                      <th className="p-2 font-medium">Include</th>
                      <th className="p-2 font-medium">Path</th>
                      <th className="p-2 font-medium">Size</th>
                      <th className="p-2 font-medium">Mode</th>
                    </tr>
                  </thead>
                  <tbody>
                    {folder.map((f) => (
                      <tr key={f.path} className="border-b last:border-0">
                        <td className="p-2">
                          <Checkbox
                            aria-label={`Include ${f.path}`}
                            checked={f.include}
                            onCheckedChange={(checked) =>
                              setFolder(
                                (list) =>
                                  list?.map((x) => (x.path === f.path ? { ...x, include: checked === true } : x)) ?? list,
                              )
                            }
                          />
                        </td>
                        <td className="p-2 font-mono text-xs">{f.path}</td>
                        <td className="p-2 whitespace-nowrap">{f.size} B</td>
                        <td className="p-2">
                          <select
                            aria-label={`Mode of ${f.path}`}
                            className="rounded-md border border-input bg-transparent px-2 py-1 text-xs"
                            value={modes[f.path] ?? '0644'}
                            onChange={(e) => setModes((m) => ({ ...m, [f.path]: e.target.value as Mode }))}
                          >
                            <option value="0644">0644</option>
                            <option value="0755">0755</option>
                          </select>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        ) : (
          <div className="space-y-2">
            <Label htmlFor="skill-archive">Archive</Label>
            <input
              id="skill-archive"
              type="file"
              accept=".tar.gz,.tgz,application/gzip"
              className="block text-sm"
              onChange={(e) => onArchive(e.target.files?.[0] ?? null)}
            />
            <p className="text-xs text-muted-foreground">
              A tar.gz archive of the skill folder, with SKILL.md at its root.
            </p>
          </div>
        )}

        <div className="grid gap-4 sm:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="skill-slug">Slug</Label>
            <Input
              id="skill-slug"
              value={slug}
              onChange={(e) => setSlug(e.target.value)}
              placeholder="example-skill"
              pattern="[a-z0-9]+(-[a-z0-9]+)*"
              maxLength={64}
              aria-describedby="skill-slug-hint"
              required
            />
            <p id="skill-slug-hint" className="text-xs text-muted-foreground">
              Lowercase letters, digits and single hyphens, at most 64 characters. It is the skill’s permanent ID.
            </p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="skill-note">Note (optional)</Label>
            <Input
              id="skill-note"
              value={note}
              onChange={(e) => setNote(e.target.value)}
              placeholder="What this skill is for"
            />
          </div>
        </div>

        <ErrorMessage error={localError} />
        {create.error && (
          <div role="alert" className="space-y-1 rounded-md bg-red-50 px-3 py-2 text-red-700 dark:bg-red-950 dark:text-red-300">
            {hint && <p className="font-medium">{hint}</p>}
            <p>{create.error instanceof Error ? create.error.message : 'Something went wrong. Try again.'}</p>
          </div>
        )}
        {pushed && pushed.warnings.length > 0 && <WarningList warnings={pushed.warnings} />}

        <div className="flex gap-2">
          <Button type="submit" disabled={create.isPending}>
            {create.isPending ? 'Creating…' : 'Create'}
          </Button>
          <Button type="button" variant="outline" onClick={() => void navigate({ to: '/skills' })}>
            Cancel
          </Button>
        </div>
      </form>
    </div>
  )
}

export function WarningList({ warnings }: { warnings: Warning[] }) {
  if (warnings.length === 0) return null
  return (
    <ul
      role="alert"
      className="list-disc space-y-1 rounded-md border border-amber-300 bg-amber-50 px-5 py-2 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200"
    >
      {warnings.map((w, i) => (
        <li key={`${w.code}-${i}`}>{w.message}</li>
      ))}
    </ul>
  )
}
