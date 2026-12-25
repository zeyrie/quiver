import { MergeView } from '@codemirror/merge'
import { useEffect, useRef } from 'react'

import { editorExtensions, shadowMount, watchColorScheme } from '@/components/editor'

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
    const mountHost = host.current
    if (!mountHost || a === b) return
    // Styled through a shadow root like Editor, so the CSP allows MergeView's styles (see shadowMount).
    const { root, inner } = shadowMount(mountHost)
    const extensions = editorExtensions({ readOnly: true, markdown: true })
    const view = new MergeView({
      parent: inner,
      root,
      a: { doc: a, extensions },
      b: { doc: b, extensions },
    })
    // Both editors follow prefers-color-scheme like Editor does.
    const stopA = watchColorScheme(view.a)
    const stopB = watchColorScheme(view.b)
    return () => {
      stopA()
      stopB()
      view.destroy()
      inner.remove()
    }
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
        <div ref={host} data-editor-host="" className="cm-diff overflow-hidden rounded-md border text-sm" />
      )}
    </figure>
  )
}
