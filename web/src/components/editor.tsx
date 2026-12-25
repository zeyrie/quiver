import { markdown } from '@codemirror/lang-markdown'
import { yamlFrontmatter } from '@codemirror/lang-yaml'
import { ChangeSet, Compartment, EditorState, Prec, type Extension, type Transaction, type TransactionSpec } from '@codemirror/state'
import { EditorView, keymap } from '@codemirror/view'
import { basicSetup } from 'codemirror'
import { useEffect, useRef } from 'react'

import { crlfFixes, lineBreakStyle, type InsertedPart } from '@/lib/line-breaks'
import { cn } from '@/lib/utils'

export interface EditorExtensionOptions {
  markdown?: boolean
  readOnly?: boolean
  onSave?: () => void
}

const themeCompartment = new Compartment()
const readOnlyCompartment = new Compartment()

// Light and dark follow the system through the CSS variables of index.css; the compartment lets the theme swap
// when prefers-color-scheme changes without rebuilding the doc.
const theme = EditorView.theme({
  '&': { color: 'var(--foreground)', backgroundColor: 'transparent', height: '100%' },
  '.cm-content': { caretColor: 'var(--foreground)', fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace' },
  '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--foreground)' },
  '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection': {
    backgroundColor: 'color-mix(in oklch, var(--primary) 18%, transparent)',
  },
  '.cm-gutters': {
    backgroundColor: 'transparent',
    color: 'var(--muted-foreground)',
    borderRight: '1px solid var(--border)',
  },
  '.cm-activeLine': { backgroundColor: 'color-mix(in oklch, var(--muted) 60%, transparent)' },
  '.cm-activeLineGutter': { backgroundColor: 'transparent' },
  '.cm-panels': { backgroundColor: 'var(--background)', color: 'var(--foreground)' },
  // The editor lives in a shadow root, so Tailwind's preflight (which resets form controls) doesn't reach the
  // search panel's input and buttons: give them the same look here.
  '.cm-panel input, .cm-panel button': {
    fontFamily: 'inherit',
    fontSize: 'inherit',
    color: 'var(--foreground)',
    backgroundColor: 'transparent',
    border: '1px solid var(--border)',
    borderRadius: '0.25rem',
  },
  '.cm-searchMatch': { backgroundColor: 'color-mix(in oklch, var(--chart-4) 35%, transparent)' },
  '.cm-tooltip': { backgroundColor: 'var(--popover)', border: '1px solid var(--border)' },
})

const darkTheme = EditorView.theme({ '&': { colorScheme: 'dark' } }, { dark: true })
const lightTheme = EditorView.theme({}, { dark: false })

function prefersDark(): boolean {
  return typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-color-scheme: dark)').matches
}

function readOnlyExtension(readOnly: boolean): Extension {
  return readOnly ? [EditorState.readOnly.of(true), EditorView.editable.of(false)] : []
}

/**
 * Keeps a CRLF document CRLF on user input: when the document being edited (the transaction's start state) has
 * mostly `\r\n` breaks, a user-input transaction (typing, Enter, paste, drop) that inserts a bare `\n` gets a
 * `\r` before it, in a follow-up transaction. Programmatic changes (an external reset, loading a file, a version
 * restored into the editor) are never rewritten: text arrives byte for byte whatever its line breaks. A document
 * with LF breaks (or ties) stays LF.
 */
const crlfInputFilter = EditorState.transactionFilter.of((tr: Transaction): Transaction | readonly TransactionSpec[] => {
  // Only what the user types, presses Enter for, pastes or drops. `isUserEvent` checks the `userEvent` annotation.
  if (!tr.docChanged || !tr.isUserEvent('input')) return tr
  // Collect what was inserted first: most keystrokes add no line break, and then the document's line-break style
  // never has to be read (a scan over the whole text, on files up to 5 MB).
  const oldDoc = tr.startState.doc
  const parts: InsertedPart[] = []
  tr.changes.iterChanges((_fromA, toA, fromB, _toB, inserted) => {
    const text = inserted.toString()
    if (text === '') return
    // Enter at the end of a CRLF line inserts between the \r and the \n (the \r belongs to the line's text, the
    // \n is the separator), or a change may remove the \r: the old \n then needs a new \r before it.
    const splitsCRLF =
      toA > 0 &&
      oldDoc.sliceString(toA - 1, toA + 1) === '\r\n' &&
      !text.endsWith('\r') &&
      tr.newDoc.sliceString(fromB + text.length, fromB + text.length + 1) === '\n'
    const afterCR = fromB > 0 && tr.newDoc.sliceString(fromB - 1, fromB) === '\r'
    const hasLF = text.includes('\n')
    if (!hasLF && !splitsCRLF) return
    parts.push({ from: fromB, text, afterCR, splitsCRLFAfter: splitsCRLF })
  })
  if (parts.length === 0) return tr
  // Something inserted has a line break (or split a CRLF pair): only now decide whether the document is CRLF.
  if (lineBreakStyle(tr.startState.doc.toString()) !== 'crlf') return tr
  const fixes = crlfFixes(parts, 'crlf')
  if (fixes.length === 0) return tr
  // A sequential follow-up applies after `tr`, so its positions are those of the document `tr` produced. The
  // line separator is '\n' (as in the editor): with the default, an inserted '\r' would count as a line break and
  // come out as '\n'.
  const changes = ChangeSet.of(
    fixes.map((f) => ({ from: f.pos, insert: f.insert })),
    tr.newDoc.length,
    '\n',
  )
  return [tr, { changes, sequential: true }]
})

/**
 * The extensions every editor uses. `lineSeparator` is fixed to '\n' so a '\r' stays in the text: CodeMirror's
 * default joins lines with '\n' and would turn CRLF into LF, and instruction bodies are saved byte for byte.
 */
export function editorExtensions(opts: EditorExtensionOptions = {}): Extension[] {
  const extensions: Extension[] = [
    EditorState.lineSeparator.of('\n'),
    crlfInputFilter,
    basicSetup,
    theme,
    themeCompartment.of(prefersDark() ? darkTheme : lightTheme),
    EditorView.lineWrapping,
    readOnlyCompartment.of(readOnlyExtension(!!opts.readOnly)),
  ]
  // Markdown files (SKILL.md, notes) may open with a YAML frontmatter block: parse that as YAML, the rest as
  // markdown, so `---` / `name: x` lines aren't highlighted as markdown headings or rules.
  if (opts.markdown) extensions.push(yamlFrontmatter({ content: markdown() }))
  if (opts.onSave) {
    const onSave = opts.onSave
    // Above the basic setup's keymap so ⌘S saves instead of being left to the browser.
    extensions.push(
      Prec.highest(
        keymap.of([
          {
            key: 'Mod-s',
            preventDefault: true,
            run: () => {
              onSave()
              return true
            },
          },
        ]),
      ),
    )
  }
  return extensions
}

/**
 * Swaps the light or dark theme of a view built with `editorExtensions` when prefers-color-scheme changes, the
 * way the browser switched. Returns the function that stops watching.
 */
export function watchColorScheme(view: EditorView): () => void {
  const media = window.matchMedia?.('(prefers-color-scheme: dark)')
  const onChange = (e: MediaQueryListEvent) => {
    view.dispatch({ effects: themeCompartment.reconfigure(e.matches ? darkTheme : lightTheme) })
  }
  media?.addEventListener?.('change', onChange)
  return () => media?.removeEventListener?.('change', onChange)
}

/**
 * The mount for a CodeMirror view inside a host element's shadow root. CodeMirror's style module (style-mod)
 * injects a `<style>` element into the document when mounted in the light DOM, which the server's
 * `style-src 'self'` CSP blocks; in a shadow root it uses constructable stylesheets (`adoptedStyleSheets`), which
 * the CSP allows. The shadow root is created once per host (StrictMode runs effects twice, and `attachShadow`
 * throws on a second call); the inner element is fresh each time and removed by the caller's cleanup.
 */
export function shadowMount(host: HTMLElement): { root: ShadowRoot; inner: HTMLDivElement } {
  const root = host.shadowRoot ?? host.attachShadow({ mode: 'open' })
  const inner = document.createElement('div')
  root.appendChild(inner)
  return { root, inner }
}

export interface EditorProps {
  value: string
  onChange?: (value: string) => void
  label: string
  markdown?: boolean
  readOnly?: boolean
  onSave?: () => void
  className?: string
  minHeight?: string
}

/**
 * A CodeMirror editor. The view is created once; `value` replaces the doc only when it differs from what the view
 * holds (an external reset, such as "Use their version"). Doc changes are reported through `onChange` with the
 * exact string the view holds.
 */
export function Editor({
  value,
  onChange,
  label,
  markdown,
  readOnly,
  onSave,
  className,
  minHeight = '20rem',
}: EditorProps) {
  const host = useRef<HTMLDivElement | null>(null)
  const view = useRef<EditorView | null>(null)
  // Keep the latest callbacks and options in refs so the view is built once and never rebuilt by a re-render.
  const onChangeRef = useRef(onChange)
  const onSaveRef = useRef(onSave)
  const readOnlyRef = useRef(readOnly)
  const markdownRef = useRef(markdown)
  onChangeRef.current = onChange
  onSaveRef.current = onSave
  readOnlyRef.current = readOnly
  markdownRef.current = markdown

  useEffect(() => {
    const mountHost = host.current
    if (!mountHost) return
    // Mounted in a shadow root so CodeMirror's styles are a constructable stylesheet, not a <style> tag (CSP).
    const { root, inner } = shadowMount(mountHost)
    const state = EditorState.create({
      doc: value,
      extensions: [
        ...editorExtensions({
          markdown: markdownRef.current,
          readOnly: readOnlyRef.current,
          onSave: () => onSaveRef.current?.(),
        }),
        EditorView.contentAttributes.of({ 'aria-label': label }),
        EditorView.updateListener.of((update) => {
          if (update.docChanged) onChangeRef.current?.(update.state.doc.toString())
        }),
      ],
    })
    const v = new EditorView({ state, parent: inner, root })
    view.current = v

    const stopWatchingTheme = watchColorScheme(v)

    return () => {
      stopWatchingTheme()
      v.destroy()
      inner.remove()
      view.current = null
    }
    // The view is built once; value and readOnly changes are handled by the effects below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // An external reset (value differs from the doc) replaces the doc without reporting a change upward.
  useEffect(() => {
    const v = view.current
    if (!v) return
    const current = v.state.doc.toString()
    if (value === current) return
    v.dispatch({ changes: { from: 0, to: current.length, insert: value } })
  }, [value])

  // Read-only follows the fragment's archived state.
  useEffect(() => {
    const v = view.current
    if (!v) return
    v.dispatch({ effects: readOnlyCompartment.reconfigure(readOnlyExtension(!!readOnly)) })
  }, [readOnly])

  // Line-break and BOM hints for what the editor holds: a CRLF and/or BOM badge under the editor when the
  // current text has them, so a save that keeps them is never a surprise.
  const hasCRLF = value.includes('\r\n')
  const hasBOM = value.startsWith('\ufeff')
  return (
    <div className="min-w-0">
      <div
        ref={host}
        data-editor-host=""
        className={cn(
          'overflow-hidden rounded-md border bg-background text-sm focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/50',
          className,
        )}
        style={{ minHeight }}
      />
      {(hasCRLF || hasBOM) && (
        <p className="mt-1 flex flex-wrap items-center gap-1 text-xs text-muted-foreground">
          {hasCRLF && (
            <span
              className="rounded border px-1 font-mono text-[10px]"
              title="This text uses Windows line breaks (CRLF). They are saved exactly as they are."
            >
              CRLF
            </span>
          )}
          {hasBOM && (
            <span
              className="rounded border px-1 font-mono text-[10px]"
              title="This text starts with a byte order mark (U+FEFF). It is saved exactly as it is."
            >
              BOM
            </span>
          )}
        </p>
      )}
    </div>
  )
}
