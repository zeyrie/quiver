import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'

import { createInstruction, instructionsQuery, invalidateLibrary } from '@/api/instructions'
import { Editor } from '@/components/editor'
import { PageHeader } from '@/components/page'
import { useStatus } from '@/components/status'
import { TargetPicker } from '@/components/targets'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { ErrorMessage } from '@/components/ui'
import { nextPosition } from '@/lib/positions'

export const Route = createFileRoute('/_app/instructions/new')({
  component: NewInstruction,
})

const SLUG_RE = /^[a-z0-9]+(-[a-z0-9]+)*$/

function NewInstruction() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const status = useStatus()
  const all = useQuery(instructionsQuery())
  const [slug, setSlug] = useState('')
  const [title, setTitle] = useState('')
  const [targets, setTargets] = useState<string[] | null>(null)
  const [body, setBody] = useState('')
  const [note, setNote] = useState('')
  const [localError, setLocalError] = useState<string | null>(null)

  const create = useMutation({
    mutationFn: () =>
      createInstruction({
        slug,
        title,
        targets,
        position: nextPosition(all.data ?? []),
        body,
        message: note,
      }),
    onSuccess: async (res) => {
      await invalidateLibrary(queryClient)
      await navigate({
        to: '/instructions/$slug',
        params: { slug: res.instruction.slug },
        state: { announce: 'Created version 1' },
      })
    },
  })

  const submit = () => {
    setLocalError(null)
    if (!SLUG_RE.test(slug) || slug.length > 64) {
      setLocalError('Use lowercase letters, digits and single hyphens, at most 64 characters.')
      return
    }
    if (!/\S/.test(title)) {
      setLocalError('A title is required.')
      return
    }
    create.mutate()
  }

  return (
    <div className="mx-auto max-w-4xl space-y-4 p-6 md:p-8">
      <PageHeader title="New instruction fragment" description="A fragment becomes part of each selected tool's global instructions." />
      <form
        onSubmit={(e) => {
          e.preventDefault()
          submit()
        }}
        className="space-y-4"
      >
        <div className="grid gap-4 sm:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="slug">Slug</Label>
            <Input
              id="slug"
              value={slug}
              onChange={(e) => setSlug(e.target.value)}
              placeholder="house-rules"
              pattern="[a-z0-9]+(-[a-z0-9]+)*"
              maxLength={64}
              aria-describedby="slug-hint"
              required
            />
            <p id="slug-hint" className="text-xs text-muted-foreground">
              Lowercase letters, digits and single hyphens, at most 64 characters. It is the fragment's permanent ID.
            </p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="title">Title</Label>
            <Input id="title" value={title} onChange={(e) => setTitle(e.target.value)} placeholder="House rules" required />
          </div>
        </div>
        <TargetPicker value={targets} onChange={setTargets} allowAll />
        <div className="space-y-1.5">
          <Label htmlFor="body">Body</Label>
          <Editor
            label="Body"
            value={body}
            onChange={setBody}
            markdown
            onSave={() => {
              if (!create.isPending) submit()
            }}
          />
          <p className="text-xs text-muted-foreground">Markdown. Saved exactly as typed.</p>
        </div>
        <div className="space-y-1.5">
          <Label htmlFor="note">Note (optional)</Label>
          <Input id="note" value={note} onChange={(e) => setNote(e.target.value)} placeholder="What this version is about" />
        </div>
        <ErrorMessage error={localError ?? create.error} />
        {status.node}
        <div className="flex gap-2">
          <Button type="submit" disabled={create.isPending}>
            {create.isPending ? 'Creating…' : 'Create'}
          </Button>
          <Button type="button" variant="outline" onClick={() => void navigate({ to: '/instructions' })}>
            Cancel
          </Button>
        </div>
      </form>
    </div>
  )
}
