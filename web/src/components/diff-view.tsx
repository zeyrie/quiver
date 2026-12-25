import { MergeView } from '@codemirror/merge'
import { useEffect, useRef } from 'react'

import { editorExtensions } from '@/components/editor'

export interface DiffViewProps {
  a: string
  b: string
  aLabel: string
  bLabel: string
}

/** A read-only side-by-side comparison of two texts, rebuilt when either changes. */
export function DiffView({ a, b, aLabel, bLabel }: DiffViewProps) {
  const host = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    const parent = host.current
    if (!parent || a === b) return
    const extensions = editorExtensions({ readOnly: true, markdown: true })
    const view = new MergeView({
      parent,
      a: { doc: a, extensions },
      b: { doc: b, extensions },
    })
    return () => view.destroy()
  }, [a, b])

  return (
    <figure className="min-w-0">
      <figcaption className="mb-1 flex flex-wrap justify-between gap-x-4 text-xs text-muted-foreground">
        <span>{aLabel}</span>
        <span>{bLabel}</span>
      </figcaption>
      {a === b ? (
        <p className="rounded-md border px-3 py-2 text-sm text-muted-foreground">No differences</p>
      ) : (
        <div ref={host} className="cm-diff overflow-hidden rounded-md border text-sm" />
      )}
    </figure>
  )
}
