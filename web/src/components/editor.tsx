import { markdown } from '@codemirror/lang-markdown'
import { Compartment, EditorState, Prec, type Extension } from '@codemirror/state'
import { EditorView, keymap } from '@codemirror/view'
import { basicSetup } from 'codemirror'
import { useEffect, useRef } from 'react'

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
 * The extensions every editor uses. `lineSeparator` is fixed to '\n' so a '\r' stays in the text: CodeMirror's
 * default joins lines with '\n' and would turn CRLF into LF, and instruction bodies are saved byte for byte.
 */
export function editorExtensions(opts: EditorExtensionOptions = {}): Extension[] {
  const extensions: Extension[] = [
    EditorState.lineSeparator.of('\n'),
    basicSetup,
    theme,
    themeCompartment.of(prefersDark() ? darkTheme : lightTheme),
    EditorView.lineWrapping,
    readOnlyCompartment.of(readOnlyExtension(!!opts.readOnly)),
  ]
  if (opts.markdown) extensions.push(markdown())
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

    const media = window.matchMedia?.('(prefers-color-scheme: dark)')
    const onThemeChange = (e: MediaQueryListEvent) => {
      v.dispatch({ effects: themeCompartment.reconfigure(e.matches ? darkTheme : lightTheme) })
    }
    media?.addEventListener?.('change', onThemeChange)

    return () => {
      media?.removeEventListener?.('change', onThemeChange)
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

  return (
    <div
      ref={host}
      data-editor-host=""
      className={cn(
        'overflow-hidden rounded-md border bg-background text-sm focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/50',
        className,
      )}
      style={{ minHeight }}
    />
  )
}
