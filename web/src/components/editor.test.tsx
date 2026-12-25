import { insertNewlineAndIndent } from '@codemirror/commands'
import { highlightingFor, syntaxTree } from '@codemirror/language'
import { EditorState } from '@codemirror/state'
import { tags as t } from '@lezer/highlight'
import { render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { describe, expect, it, vi } from 'vitest'

import { DiffView } from '@/components/diff-view'
import { editorShadowRoots, editorView, typeInto } from '@/test/editor'

import { Editor, darkHighlight, editorExtensions, lightHighlight } from './editor'

describe('editorExtensions', () => {
  it('keeps CRLF, lone CR, trailing spaces, a BOM and blank lines exactly as given', () => {
    const s = '\ufeffa\r\nb  \rc\t\n\n'
    const state = EditorState.create({ doc: s, extensions: editorExtensions({ markdown: true }) })
    expect(state.doc.toString()).toBe(s)
  })

  it('keeps a missing final newline as is', () => {
    const s = 'no newline at the end'
    const state = EditorState.create({ doc: s, extensions: editorExtensions() })
    expect(state.doc.toString()).toBe(s)
  })
})

describe('markdown with YAML front matter', () => {
  it('parses a --- block as front matter and the body as markdown (no heading styling on the front matter)', () => {
    const doc = '---\nname: x\ntitle: Not a heading\n---\n\n# Title\n\nBody text\n'
    const state = EditorState.create({ doc, extensions: editorExtensions({ markdown: true }) })
    const tree = syntaxTree(state)
    const names: string[] = []
    tree.iterate({ enter: (n) => void names.push(n.name) })
    expect(names).toContain('Frontmatter')
    // The body heading is still a markdown heading.
    expect(names).toContain('ATXHeading1')
    // Nothing inside the front matter is parsed as markdown headings or a rule.
    const frontmatterEnd = doc.indexOf('---\n\n') + 3
    const headingNames = new Set(['ATXHeading1', 'ATXHeading2', 'SetextHeading1', 'SetextHeading2', 'HorizontalRule'])
    const bad: string[] = []
    tree.iterate({
      enter: (n) => {
        if (n.from < frontmatterEnd && headingNames.has(n.name)) bad.push(`${n.name}@${n.from}`)
      },
    })
    expect(bad).toEqual([])
    // `name: x` is a YAML key, not a markdown paragraph or heading.
    const nameStart = doc.indexOf('name: x')
    const nodeAtName = tree.resolveInner(nameStart + 1, 1)
    let cur: typeof nodeAtName | null = nodeAtName
    let inYaml = false
    while (cur) {
      if (cur.name === 'Frontmatter' || cur.name === 'BlockMapping' || cur.name === 'Pair') inYaml = true
      cur = cur.parent
    }
    expect(inYaml).toBe(true)
  })

  it('plain markdown without front matter is unchanged', () => {
    const state = EditorState.create({ doc: '# Title\n\n- item\n', extensions: editorExtensions({ markdown: true }) })
    const names: string[] = []
    syntaxTree(state).iterate({ enter: (n) => void names.push(n.name) })
    expect(names).toContain('ATXHeading1')
    expect(names).not.toContain('Frontmatter')
  })
})

describe('syntax colours follow the color scheme', () => {
  it('uses the dark highlight style in dark mode and the light one in light mode, switching on the media query', () => {
    // A matchMedia stub whose listeners can be recorded and fired, for prefers-color-scheme.
    const listeners: ((e: MediaQueryListEvent) => void)[] = []
    const mediaState = { matches: true }
    const media = {
      get matches() {
        return mediaState.matches
      },
      media: '(prefers-color-scheme: dark)',
      onchange: null,
      addEventListener: (_type: string, l: (e: MediaQueryListEvent) => void) => void listeners.push(l),
      removeEventListener: (_type: string, l: (e: MediaQueryListEvent) => void) => {
        const i = listeners.indexOf(l)
        if (i >= 0) listeners.splice(i, 1)
      },
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    } as unknown as MediaQueryList
    const original = window.matchMedia
    window.matchMedia = () => media
    try {
      const doc = '---\nname: x\n---\n\n# Title\n'
      const { container, unmount } = render(
        <Editor label="Body" value={doc} onChange={() => {}} markdown />,
      )
      const view = editorView(container)
      // The YAML key "name" is tags.definition(tags.propertyName) from the yaml parser.
      const keyTag = t.definition(t.propertyName)
      const darkClass = darkHighlight.style([keyTag])
      const lightClass = lightHighlight.style([keyTag])
      expect(darkClass).toBeTruthy()
      expect(lightClass).toBeTruthy()
      expect(darkClass).not.toBe(lightClass)
      // A tag only our styles define (the default fallback style does not): the active highlighter must be ours.
      expect(darkHighlight.style([t.propertyName])).toBeTruthy()
      // Dark: our dark style is the active highlighter; the light one (and the fallback) is not.
      expect(highlightingFor(view.state, [keyTag])).toBe(darkClass)
      expect(highlightingFor(view.state, [keyTag])).not.toBe(lightClass)
      expect(highlightingFor(view.state, [t.propertyName])).toBe(darkHighlight.style([t.propertyName]))
      // The rendered YAML key span carries the dark class.
      const keySpan = Array.from(container.querySelectorAll('[data-editor-host]')).flatMap((h) =>
        Array.from(h.shadowRoot?.querySelectorAll('.cm-line span') ?? []),
      ).find((el) => el.textContent === 'name')
      expect(keySpan?.className).toContain(darkClass)

      // Switch the scheme to light: the media-query listener reconfigures the compartment with the light style.
      mediaState.matches = false
      for (const l of [...listeners]) l({ matches: false } as MediaQueryListEvent)
      expect(highlightingFor(view.state, [keyTag])).toBe(lightClass)
      expect(highlightingFor(view.state, [keyTag])).not.toBe(darkClass)
      expect(highlightingFor(view.state, [t.propertyName])).toBe(lightHighlight.style([t.propertyName]))
      const lightSpan = Array.from(container.querySelectorAll('[data-editor-host]')).flatMap((h) =>
        Array.from(h.shadowRoot?.querySelectorAll('.cm-line span') ?? []),
      ).find((el) => el.textContent === 'name')
      expect(lightSpan?.className).toContain(lightClass)
      expect(lightSpan?.className).not.toContain(darkClass)
      unmount()
    } finally {
      window.matchMedia = original
    }
  })

  it('dark and light syntax styles cover the tokens the editor highlights (front matter, marks, code)', () => {
    const covered = [
      t.heading,
      t.emphasis,
      t.strong,
      t.link,
      t.url,
      t.monospace,
      t.quote,
      t.list,
      t.definition(t.propertyName),
      t.propertyName,
      t.string,
      t.number,
      t.bool,
      t.atom,
      t.keyword,
      t.comment,
      t.meta,
      t.processingInstruction,
      t.contentSeparator,
      t.punctuation,
    ]
    covered.forEach((tag, i) => {
      expect(darkHighlight.style([tag]), `dark tag #${i}`).toBeTruthy()
      expect(lightHighlight.style([tag]), `light tag #${i}`).toBeTruthy()
    })
  })

  it('a DiffView gets the same scheme-specific highlighting (it shares editorExtensions)', () => {
    const doc = '---\nname: x\n---\n# one\n'
    const state = EditorState.create({
      doc,
      extensions: editorExtensions({ markdown: true, readOnly: true }),
    })
    // A fresh extension list starts in light (jsdom has no dark preference): the light highlighter is active.
    expect(highlightingFor(state, [t.definition(t.propertyName)])).toBe(lightHighlight.style([t.definition(t.propertyName)]))
  })
})

describe('Editor', () => {
  it('shows the exact string in the CodeMirror view', () => {
    const s = '\ufeffa\r\nb  \rc\t\n\n'
    const { container } = render(<Editor label="Body" value={s} onChange={() => {}} markdown />)
    const view = editorView(container)
    expect(view.state.doc.toString()).toBe(s)
  })

  it('reports the changed doc with its exact bytes', () => {
    const onChange = vi.fn()
    const { container } = render(<Editor label="Body" value={'a\r\nb  \n'} onChange={onChange} />)
    const view = editorView(container)
    view.dispatch({ changes: { from: view.state.doc.length, insert: 'c' } })
    expect(onChange).toHaveBeenLastCalledWith('a\r\nb  \nc')
  })

  it('replaces the doc on an external reset', () => {
    const onChange = vi.fn()
    const { container, rerender } = render(<Editor label="Body" value="mine" onChange={onChange} />)
    rerender(<Editor label="Body" value="theirs" onChange={onChange} />)
    expect(editorView(container).state.doc.toString()).toBe('theirs')
  })

  it('labels the editable area for assistive technology', () => {
    const { container } = render(<Editor label="Instructions body" value="x" onChange={() => {}} />)
    // The editor's DOM sits in the host's shadow root; aria-label stays on .cm-content via contentAttributes.
    const [root] = editorShadowRoots(container)
    expect(root).toBeTruthy()
    expect(root.querySelector('.cm-content')?.getAttribute('aria-label')).toBe('Instructions body')
  })

  it('mounts the editor and a diff view in shadow roots, adding no <style> element to document.head', () => {
    const stylesBefore = document.head.querySelectorAll('style').length
    const { container } = render(
      <StrictMode>
        <Editor label="Body" value="a" onChange={() => {}} markdown />
        <DiffView a="one" b="two" aLabel="Theirs" bLabel="Mine" />
      </StrictMode>,
    )
    expect(document.head.querySelectorAll('style').length).toBe(stylesBefore)
    const hosts = Array.from(container.querySelectorAll<HTMLElement>('[data-editor-host]'))
    expect(hosts.length).toBe(2)
    for (const host of hosts) {
      expect(host.shadowRoot).toBeTruthy()
    }
    expect(hosts[0].shadowRoot!.querySelector('.cm-editor')).toBeTruthy()
    expect(hosts[0].shadowRoot!.querySelector('.cm-content')).toBeTruthy()
    expect(hosts[1].shadowRoot!.querySelector('.cm-mergeView')).toBeTruthy()
    // No CodeMirror markup leaks into the light DOM.
    expect(container.querySelector('.cm-editor')).toBeNull()
    expect(container.querySelector('.cm-mergeView')).toBeNull()
    // Under StrictMode's double effect the same shadow root is reused (attachShadow doesn't throw).
    expect(container.querySelectorAll('[data-editor-host]').length).toBe(2)
  })

  it('on a CRLF document, Enter and typed text insert only CRLF breaks', () => {
    const { container } = render(<Editor label="Body" value={'one\r\ntwo\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    // Put the cursor at the end of line 1 and press Enter.
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    insertNewlineAndIndent(view)
    expect(view.state.doc.toString()).toBe('one\r\n\r\ntwo\r\n')
    // Then type a character where the cursor is (the fresh line).
    typeInto(view, 'x', view.state.selection.main.head)
    expect(view.state.doc.toString()).toBe('one\r\nx\r\ntwo\r\n')
    expect(view.state.doc.toString().replace(/\r\n/g, '')).not.toContain('\n')
    expect(view.state.doc.toString().replace(/\r\n/g, '')).not.toContain('\r')
  })

  it('on a CRLF document, Enter with the cursor just before the \\r of a CRLF pair still makes one CRLF break', () => {
    const { container } = render(<Editor label="Body" value={'one\r\ntwo\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    // Position of the \r itself (before the \n separator): Enter there replaces the \r; the pair must stay whole.
    view.dispatch({ selection: { anchor: 3 } })
    insertNewlineAndIndent(view)
    expect(view.state.doc.toString().replace(/\r\n/g, '')).not.toContain('\n')
    expect(view.state.doc.toString().replace(/\r\n/g, '')).not.toContain('\r')
    expect(view.state.doc.toString()).toBe('one\r\n\r\ntwo\r\n')
  })

  it('on a CRLF document, pasting "a\nb" gives "a\r\nb"', () => {
    const { container } = render(<Editor label="Body" value={'one\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: 0 } })
    view.dispatch({ changes: { from: 0, insert: 'a\nb' }, userEvent: 'input.paste' })
    expect(view.state.doc.toString()).toBe('a\r\nbone\r\n')
  })

  it('an LF document stays LF on Enter', () => {
    const { container } = render(<Editor label="Body" value={'one\ntwo\n'} onChange={() => {}} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: 3 } })
    insertNewlineAndIndent(view)
    expect(view.state.doc.toString()).toBe('one\n\ntwo\n')
    expect(view.state.doc.toString()).not.toContain('\r')
  })

  it('an external reset of a CRLF document to LF text keeps the LF text exactly (programmatic changes are not rewritten)', () => {
    const lf = 'a\nb\nc\n'
    const { container, rerender } = render(<Editor label="Body" value={'x\r\ny\r\n'} onChange={() => {}} />)
    rerender(<Editor label="Body" value={lf} onChange={() => {}} />)
    const view = editorView(container)
    expect(view.state.doc.toString()).toBe(lf)
    // Not even a programmatic dispatch that replaces the whole doc is CRLF-fixed.
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: 'p\nq\n' } })
    expect(view.state.doc.toString()).toBe('p\nq\n')
  })

  it('shows CRLF and BOM badges under the editor according to the text', () => {
    const { container, rerender } = render(<Editor label="Body" value={'a\nb'} onChange={() => {}} />)
    expect(container.textContent).not.toContain('CRLF')
    expect(container.textContent).not.toContain('BOM')
    rerender(<Editor label="Body" value={'a\r\nb'} onChange={() => {}} />)
    expect(screen.getByText('CRLF')).toBeTruthy()
    expect(screen.queryByText('BOM')).toBeNull()
    rerender(<Editor label="Body" value={'\ufeffa\nb'} onChange={() => {}} />)
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.getByText('BOM')).toBeTruthy()
    rerender(<Editor label="Body" value={'\ufeffa\r\nb'} onChange={() => {}} />)
    expect(screen.getByText('CRLF')).toBeTruthy()
    expect(screen.getByText('BOM')).toBeTruthy()
  })

  it('runs onSave on Ctrl+S', () => {
    const onSave = vi.fn()
    const { container } = render(<Editor label="Body" value="x" onSave={onSave} />)
    const view = editorView(container)
    view.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 's', code: 'KeyS', ctrlKey: true, bubbles: true, cancelable: true }),
    )
    expect(onSave).toHaveBeenCalledTimes(1)
  })
})
