import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { ArrowDown, ArrowUp, Plus } from 'lucide-react'
import { useState } from 'react'

import { instructionsQuery, invalidateLibrary, reorderInstructions } from '@/api/instructions'
import { PageHeader } from '@/components/page'
import { useStatus } from '@/components/status'
import { TargetBadges } from '@/components/targets'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { ErrorMessage } from '@/components/ui'
import { formatBytes } from '@/lib/bytes'
import { errorCode } from '@/lib/problems'

interface InstructionsSearch {
  archived?: boolean
}

export const Route = createFileRoute('/_app/instructions/')({
  validateSearch: (search: Record<string, unknown>): InstructionsSearch => ({
    archived: search.archived === true || search.archived === 'true' || undefined,
  }),
  component: Instructions,
})

function Instructions() {
  const { archived = false } = Route.useSearch()
  const navigate = Route.useNavigate()
  const queryClient = useQueryClient()
  const list = useQuery(instructionsQuery(archived))
  const status = useStatus()
  const rows = list.data ?? []
  const [moveError, setMoveError] = useState<unknown>(null)

  // One request with the whole new order of the non-archived fragments, then everything that depends on order is
  // refetched.
  const move = useMutation({
    mutationFn: (slugs: string[]) => reorderInstructions(slugs),
    onSuccess: async () => {
      await invalidateLibrary(queryClient)
      status.announce('Order saved')
    },
    onError: async (err) => {
      // Refetch everything that depends on order, so the list matches the server. The mutation stays pending (and
      // the move buttons disabled) until the reload has finished; the error shows once it has, so "It has been
      // reloaded" is true when it is read.
      await invalidateLibrary(queryClient)
      // 409 stale_order: a fragment was added, archived or restored since the list loaded. Nothing was saved.
      setMoveError(
        errorCode(err) === 'stale_order'
          ? new Error('The list of fragments changed since it loaded, so the order wasn’t saved. It has been reloaded: check it and move again.')
          : err,
      )
    },
  })

  // The order that matters is the non-archived rows': archived fragments are in no manifest and stay where they
  // are. With "Show archived" on, a move goes one step in the non-archived list, whatever archived rows sit
  // between them in the table.
  const activeRows = rows.filter((r) => !r.archived_at)
  const onMove = (slug: string, step: -1 | 1) => {
    const from = activeRows.findIndex((r) => r.slug === slug)
    const to = from + step
    if (from < 0 || to < 0 || to >= activeRows.length) return
    const slugs = activeRows.map((r) => r.slug)
    ;[slugs[from], slugs[to]] = [slugs[to], slugs[from]]
    setMoveError(null)
    move.mutate(slugs)
  }

  return (
    <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
      <PageHeader
        title="Instructions"
        description="Fragments that make up each tool's global instructions, in this order."
        actions={
          <Button asChild>
            <Link to="/instructions/new">
              <Plus className="size-4" aria-hidden="true" />
              New fragment
            </Link>
          </Button>
        }
      />

      <div className="flex items-center gap-2 text-sm">
        <Checkbox
          id="show-archived"
          checked={archived}
          onCheckedChange={(checked) => void navigate({ search: checked === true ? { archived: true } : {} })}
        />
        <label htmlFor="show-archived">Show archived</label>
      </div>

      <ErrorMessage error={list.error ?? moveError} />
      {status.node}

      {list.isSuccess && rows.length === 0 ? (
        <div className="rounded-xl border p-6 text-sm text-muted-foreground">
          No instruction fragments yet.{' '}
          <Link to="/instructions/new" className="underline">
            Create one
          </Link>
          .
        </div>
      ) : (
        <div className="overflow-x-auto rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Title</TableHead>
                <TableHead>Scope</TableHead>
                <TableHead className="text-right">Size</TableHead>
                <TableHead>Version</TableHead>
                <TableHead>Updated</TableHead>
                <TableHead className="text-right">Order</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((f) => {
                const activeIndex = activeRows.findIndex((r) => r.slug === f.slug)
                const movable = !f.archived_at && activeIndex >= 0
                return (
                <TableRow key={f.slug}>
                  <TableCell className="min-w-0">
                    <Link
                      to="/instructions/$slug"
                      params={{ slug: f.slug }}
                      className="font-medium underline-offset-2 hover:underline"
                    >
                      {f.title}
                    </Link>
                    {f.archived_at && (
                      <Badge variant="outline" className="ml-2">
                        Archived
                      </Badge>
                    )}
                    <div className="font-mono text-xs text-muted-foreground">{f.slug}</div>
                  </TableCell>
                  <TableCell>
                    <TargetBadges targets={f.targets} />
                  </TableCell>
                  <TableCell className="text-right whitespace-nowrap">{formatBytes(f.size)}</TableCell>
                  <TableCell className="whitespace-nowrap">v{f.current_version}</TableCell>
                  <TableCell className="whitespace-nowrap">
                    <time dateTime={f.updated_at} title={new Date(f.updated_at).toLocaleString()}>
                      {new Date(f.updated_at).toLocaleDateString()}
                    </time>
                  </TableCell>
                  <TableCell className="text-right">
                    <div className="inline-flex gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={`Move ${f.title} up`}
                        disabled={!movable || move.isPending || activeIndex === 0}
                        onClick={() => onMove(f.slug, -1)}
                      >
                        <ArrowUp className="size-4" aria-hidden="true" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={`Move ${f.title} down`}
                        disabled={!movable || move.isPending || activeIndex === activeRows.length - 1}
                        onClick={() => onMove(f.slug, 1)}
                      >
                        <ArrowDown className="size-4" aria-hidden="true" />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </div>
      )}
      <p className="text-xs text-muted-foreground">The order applies in every profile.</p>
    </div>
  )
}
