import { markdown } from '@codemirror/lang-markdown'
import { yamlFrontmatter } from '@codemirror/lang-yaml'
import { HighlightStyle, indentService, syntaxHighlighting } from '@codemirror/language'
import { tags as t } from '@lezer/highlight'
import { Compartment, EditorState, Prec, Text, type Extension } from '@codemirror/state'
import { EditorView, keymap } from '@codemirror/view'
import { basicSetup } from 'codemirror'
import { useEffect, useRef, useState } from 'react'

import { crlfPasted, lineBreakBadge, type LineBreakBadge, type LineSeparator } from '@/lib/line-breaks'
import { cn } from '@/lib/utils'

export interface EditorExtensionOptions {
  markdown?: boolean
  readOnly?: boolean
  onSave?: () => void
  /**
   * CodeMirror's line separator: '\r\n' for a document whose breaks are mostly CRLF (the Editor picks it, and
   * switches it when an external reset changes the text). The default '\n' is what the read-only DiffView uses,
   * so there line-ending differences show as special characters.
   */
  lineSeparator?: LineSeparator
}

const themeCompartment = new Compartment()
const readOnlyCompartment = new Compartment()
const separatorCompartment = new Compartment()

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

// Syntax colours. `basicSetup` registers CodeMirror's `defaultHighlightStyle` only as a *fallback* highlighter
// (syntaxHighlighting(defaultHighlightStyle, { fallback: true })). A non-fallback one registered here takes
// precedence: getHighlighters (in @codemirror/language) returns the non-fallback highlighters whenever there are
// any and ignores the fallback. Both styles live in the same compartment as the theme, swapped together.

/** Light syntax colours: the same choices as CodeMirror's `defaultHighlightStyle`, plus YAML keys. */
export const lightHighlight = HighlightStyle.define([
  { tag: t.meta, color: '#404740' },
  { tag: t.link, textDecoration: 'underline' },
  { tag: t.heading, textDecoration: 'underline', fontWeight: 'bold' },
  { tag: t.emphasis, fontStyle: 'italic' },
  { tag: t.strong, fontWeight: 'bold' },
  { tag: t.strikethrough, textDecoration: 'line-through' },
  // Inline code and code blocks: a subdued blue, as in many light themes.
  { tag: t.monospace, color: '#116' },
  { tag: t.quote, color: '#5a5a5a', fontStyle: 'italic' },
  { tag: t.list, color: '#116' },
  { tag: t.keyword, color: '#708' },
  { tag: [t.atom, t.bool, t.url, t.contentSeparator, t.labelName], color: '#219' },
  { tag: [t.literal, t.inserted], color: '#164' },
  { tag: [t.string, t.deleted], color: '#a11' },
  { tag: [t.regexp, t.escape, t.special(t.string)], color: '#e40' },
  { tag: t.definition(t.variableName), color: '#00f' },
  { tag: t.local(t.variableName), color: '#30a' },
  { tag: [t.typeName, t.namespace], color: '#085' },
  { tag: t.className, color: '#167' },
  { tag: [t.special(t.variableName), t.macroName], color: '#256' },
  { tag: [t.definition(t.propertyName), t.propertyName], color: '#00c' },
  { tag: [t.processingInstruction, t.punctuation, t.separator, t.bracket], color: '#607080' },
  { tag: t.comment, color: '#940' },
  { tag: t.invalid, color: '#f00' },
])

/**
 * Dark syntax colours, readable on the console's dark background (--background: oklch(0.145 0 0) ≈ #0a0a0a,
 * relative luminance 0.003). Contrast ratios below are against #0a0a0a; every text colour is at least 6.4:1
 * (the 4.5:1 target for body text).
 */
export const darkHighlight = HighlightStyle.define([
  // Headings: light near-white, bold (16.8:1); the underline defaultHighlightStyle adds looks heavy in dark.
  { tag: t.heading, color: '#e6edf3', fontWeight: 'bold' },
  { tag: t.emphasis, fontStyle: 'italic' },
  { tag: t.strong, fontWeight: 'bold' },
  { tag: t.strikethrough, textDecoration: 'line-through' },
  // Links and URLs: light blue (10.2:1), underlined as links.
  { tag: [t.link, t.url], color: '#79c0ff', textDecoration: 'underline' },
  // Inline code and code blocks: very light blue (12.9:1).
  { tag: t.monospace, color: '#a5d6ff' },
  // Quotes: muted grey (7.9:1), italic to set them apart from body text.
  { tag: t.quote, color: '#9aa5b1', fontStyle: 'italic' },
  // Lists (their marks and text): light violet (10.2:1).
  { tag: t.list, color: '#d2a8ff' },
  // YAML keys: the yaml parser emits definition(propertyName) for "Key/Literal Key/QuotedLiteral"; plain
  // propertyName covers other grammars. Light blue (10.2:1).
  { tag: [t.definition(t.propertyName), t.propertyName], color: '#79c0ff' },
  // Strings: very light blue (12.9:1); numbers: warm yellow (12.8:1).
  { tag: [t.string, t.deleted], color: '#a5d6ff' },
  { tag: [t.number, t.integer, t.float], color: '#f2cc60' },
  // Booleans, null and atoms: orange (10.2:1).
  { tag: [t.atom, t.bool, t.null, t.literal, t.inserted], color: '#ffa657' },
  // Keywords: soft red (7.9:1).
  { tag: [t.keyword, t.controlKeyword, t.operatorKeyword, t.modifier], color: '#ff7b72' },
  // Comments: grey (6.4:1), italic.
  { tag: [t.comment, t.lineComment, t.blockComment, t.docComment], color: '#8b949e', fontStyle: 'italic' },
  // ---- markers and markdown marks: the front-matter "---" lines are tags.meta (lang-yaml's DashLine), a markdown
  // rule is contentSeparator, and heading/list/emphasis/code marks are processingInstruction; punctuation,
  // separators and brackets are dimmed grey (6.4:1–7.9:1) so the markers stay visible but quiet.
  { tag: [t.meta, t.processingInstruction], color: '#8b949e' },
  { tag: [t.contentSeparator, t.punctuation, t.separator, t.bracket], color: '#9aa5b1' },
  { tag: [t.regexp, t.escape, t.special(t.string)], color: '#ffa657' },
  { tag: t.definition(t.variableName), color: '#7ee787' },
  { tag: t.local(t.variableName), color: '#d2a8ff' },
  { tag: [t.typeName, t.namespace, t.className], color: '#7ee787' },
  { tag: [t.special(t.variableName), t.macroName, t.labelName], color: '#79c0ff' },
  // Invalid text: soft red (7.9:1).
  { tag: t.invalid, color: '#ff7b72' },
])

/**
 * What the theme compartment holds: the light or dark editor theme and its syntax colours together. A
 * non-fallback syntaxHighlighting replaces basicSetup's fallback defaultHighlightStyle, so the light and dark
 * syntax colours never leak into the other scheme.
 */
function themeFor(dark: boolean): Extension {
  return [dark ? darkTheme : lightTheme, syntaxHighlighting(dark ? darkHighlight : lightHighlight)]
}

function prefersDark(): boolean {
  return typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-color-scheme: dark)').matches
}

function readOnlyExtension(readOnly: boolean): Extension {
  return readOnly ? [EditorState.readOnly.of(true), EditorView.editable.of(false)] : []
}

/**
 * Pasted or dropped text into a document whose separator is '\r\n'. CodeMirror splits the inserted string on the
 * document's line separator only, so a bare '\n' in pasted text would stay inside a line: make every bare '\n'
 * CRLF here, before that split. A document with '\n' breaks takes pasted text as it is.
 */
const crlfPasteFilter = EditorView.clipboardInputFilter.of((text, state) =>
  state.lineBreak === '\r\n' ? crlfPasted(text) : text,
)

/**
 * Indentation when pressing Enter on line 1 of a file that starts with a byte order mark. The BOM (U+FEFF) is the
 * first character of line 1 and JavaScript's `\s` matches it, so insertNewlineAndIndent's fallback (the leading
 * whitespace of the line, when the language gives no indentation) would count it as one column and indent the new
 * line by a space. Answer for line 1 of a BOM-prefixed document with the indentation of the text after the BOM;
 * return undefined everywhere else so the language decides.
 */
const bomIndentService = indentService.of((cx, pos) => {
  // -1: the line as it is before the cursor (insertNewlineAndIndent simulates a line break at pos).
  const line = cx.lineAt(pos, -1)
  if (line.from !== 0 || !line.text.startsWith('\ufeff')) return undefined
  const tabSize = cx.state.tabSize
  let col = 0
  for (const ch of line.text.slice(1)) {
    if (ch === ' ') col++
    else if (ch === '\t') col += tabSize - (col % tabSize)
    else break
  }
  return col
})

/**
 * The extensions every editor uses. The line separator is chosen per document (opts.lineSeparator, default '\n'):
 * under '\r\n' a line break is one CRLF and a lone '\n' or '\r' stays inside a line, so End, Backspace, Delete
 * and Enter treat a CRLF as one break and text is saved byte for byte.
 */
export function editorExtensions(opts: EditorExtensionOptions = {}): Extension[] {
  const extensions: Extension[] = [
    separatorCompartment.of(EditorState.lineSeparator.of(opts.lineSeparator ?? '\n')),
    crlfPasteFilter,
    bomIndentService,
    basicSetup,
    theme,
    themeCompartment.of(themeFor(prefersDark())),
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
    view.dispatch({ effects: themeCompartment.reconfigure(themeFor(e.matches)) })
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
  // The line-ending and BOM badges, computed when a text is loaded and on an external reset, not per render.
  const [badge, setBadge] = useState<LineBreakBadge>(() => lineBreakBadge(value))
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
          // The separator is decided from the initial text (EditorState.create splits `doc` on it).
          lineSeparator: lineBreakBadge(value).separator,
        }),
        EditorView.contentAttributes.of({ 'aria-label': label }),
        EditorView.updateListener.of((update) => {
          if (update.docChanged) onChangeRef.current?.(update.state.sliceDoc())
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

  // An external reset (value differs from the doc) replaces the doc without reporting a change upward. The
  // separator is chosen again from the new text and switched in the same transaction.
  useEffect(() => {
    const v = view.current
    if (!v) return
    const current = v.state.sliceDoc()
    if (value === current) return
    const next = lineBreakBadge(value)
    // The replacement text is a Text split on the NEW separator, not a string: CodeMirror splits a
    // `changes.insert` string with the start state's line separator (resolveTransactionInner reads the facet
    // from the state being updated), which is still the old one when the separator is reconfigured in the same
    // transaction. A string would mis-split the reset text (LF -> CRLF text gives "a\r\r\nb").
    v.dispatch({
      changes: { from: 0, to: v.state.doc.length, insert: Text.of(value.split(next.separator)) },
      effects: separatorCompartment.reconfigure(EditorState.lineSeparator.of(next.separator)),
    })
    setBadge(next)
  }, [value])

  // Read-only follows the fragment's archived state.
  useEffect(() => {
    const v = view.current
    if (!v) return
    v.dispatch({ effects: readOnlyCompartment.reconfigure(readOnlyExtension(!!readOnly)) })
  }, [readOnly])

  // One line-ending badge and/or a BOM badge under the editor, for the text the badge state was computed from:
  // so a save that keeps these bytes is never a surprise. "Mixed" replaces "CRLF" when both kinds of break occur.
  const { lineEnding, separator, bom } = badge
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
      {(lineEnding !== null || bom) && (
        <p className="mt-1 flex flex-wrap items-center gap-1 text-xs text-muted-foreground">
          {lineEnding === 'mixed' && (
            <span
              className="rounded border px-1 font-mono text-[10px]"
              title={`This file uses both CRLF and LF line breaks; new lines use ${separator === '\r\n' ? 'CRLF' : 'LF'}.`}
            >
              Mixed line endings
            </span>
          )}
          {lineEnding === 'crlf' && (
            <span
              className="rounded border px-1 font-mono text-[10px]"
              title="This text uses Windows line breaks (CRLF). They are saved exactly as they are."
            >
              CRLF
            </span>
          )}
          {bom && (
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
