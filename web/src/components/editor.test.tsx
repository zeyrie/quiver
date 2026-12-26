import {
  cursorLineEnd,
  deleteCharBackward,
  deleteCharForward,
  insertNewlineAndIndent,
} from '@codemirror/commands'
import { ensureSyntaxTree, highlightingFor } from '@codemirror/language'
import { EditorState } from '@codemirror/state'
import { tags as t } from '@lezer/highlight'
import { render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { describe, expect, it, onTestFinished, vi } from 'vitest'

import { DiffView } from '@/components/diff-view'
import { dropInto, editorShadowRoots, editorView, pasteInto, typeInto } from '@/test/editor'

import { Editor, darkHighlight, editorExtensions, lightHighlight } from './editor'

describe('editorExtensions', () => {
  it('keeps CRLF, lone CR, trailing spaces, a BOM and blank lines exactly as given', () => {
    const s = '\ufeffa\r\nb  \rc\t\n\n'
    const state = EditorState.create({ doc: s, extensions: editorExtensions({ markdown: true }) })
    expect(state.sliceDoc()).toBe(s)
  })

  it('keeps a missing final newline as is', () => {
    const s = 'no newline at the end'
    const state = EditorState.create({ doc: s, extensions: editorExtensions() })
    expect(state.sliceDoc()).toBe(s)
  })
})

describe('markdown with YAML front matter', () => {
  it('parses a --- block as front matter and the body as markdown (no heading styling on the front matter)', () => {
    const doc = '---\nname: x\ntitle: Not a heading\n---\n\n# Title\n\nBody text\n'
    const state = EditorState.create({ doc, extensions: editorExtensions({ markdown: true }) })
    // syntaxTree() returns only what the parser finished within its time budget, which on a busy machine may stop
    // before the front matter; ensureSyntaxTree parses the whole document first.
    const tree = ensureSyntaxTree(state, state.doc.length, 10_000)!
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
    ensureSyntaxTree(state, state.doc.length, 10_000)!.iterate({ enter: (n) => void names.push(n.name) })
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
    expect(view.state.sliceDoc()).toBe(s)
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
    expect(editorView(container).state.sliceDoc()).toBe('theirs')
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

  it('replaces the doc on an external reset, switching the line separator with it', () => {
    const onChange = vi.fn()
    const { container, rerender } = render(<Editor label="Body" value={'x\r\ny\r\n'} onChange={onChange} />)
    const view = editorView(container)
    expect(view.state.lineBreak).toBe('\r\n')
    rerender(<Editor label="Body" value={'p\nq\n'} onChange={onChange} />)
    // CRLF -> LF: the LF text arrives exactly and the separator becomes '\n'.
    expect(view.state.sliceDoc()).toBe('p\nq\n')
    expect(view.state.lineBreak).toBe('\n')
    expect(view.state.doc.lines).toBe(3)
    // LF -> mixed mostly-CRLF text: the text is split with the NEW separator (a plain insert string would be
    // split with the old '\n' and give "a\r\r\nb\r\rc...").
    rerender(<Editor label="Body" value={'a\r\nb\r\nc\nd\r\n'} onChange={onChange} />)
    expect(view.state.sliceDoc()).toBe('a\r\nb\r\nc\nd\r\n')
    expect(view.state.lineBreak).toBe('\r\n')
    expect(view.state.doc.lines).toBe(4)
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

describe('CRLF documents (lineSeparator "\\r\\n")', () => {
  const hasLoneCR = (s: string) => s.replace(/\r\n/g, '').includes('\r')
  const hasLoneLF = (s: string) => s.replace(/\r\n/g, '').includes('\n')

  it('End then typing X at the end of line 1: no lone \\r', () => {
    const onChange = vi.fn()
    const { container } = render(<Editor label="Body" value={'Line one\r\ntwo\r\n'} onChange={onChange} />)
    const view = editorView(container)
    cursorLineEnd(view)
    // End is after the text of line 1, before the CRLF (the \r is not a character of the line).
    expect(view.state.selection.main.head).toBe(view.state.doc.line(1).to)
    expect(view.state.selection.main.head).toBe(8)
    typeInto(view, 'X', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('Line oneX\r\ntwo\r\n')
    expect(onChange).toHaveBeenLastCalledWith('Line oneX\r\ntwo\r\n')
    expect(view.state.selection.main.head).toBe(9)
    expect(view.state.doc.lines).toBe(3) // "Line one X", "two", ""
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('Backspace at the start of line 2 joins the lines and leaves no \\r', () => {
    const onChange = vi.fn()
    const { container } = render(<Editor label="Body" value={'aaa\r\nbbb\r\nccc'} onChange={onChange} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: view.state.doc.line(2).from } })
    expect(view.state.selection.main.head).toBe(4)
    deleteCharBackward(view)
    expect(view.state.sliceDoc()).toBe('aaabbb\r\nccc')
    expect(onChange).toHaveBeenLastCalledWith('aaabbb\r\nccc')
    expect(view.state.selection.main.head).toBe(3)
    expect(view.state.doc.lines).toBe(2)
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('Delete at the end of line 1 joins the lines and leaves no \\r', () => {
    const { container } = render(<Editor label="Body" value={'aaa\r\nbbb\r\nccc'} onChange={() => {}} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    expect(view.state.selection.main.head).toBe(3)
    deleteCharForward(view)
    expect(view.state.sliceDoc()).toBe('aaabbb\r\nccc')
    expect(view.state.selection.main.head).toBe(3)
    expect(view.state.doc.lines).toBe(2)
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('Enter and typed text insert only CRLF breaks', () => {
    const { container } = render(<Editor label="Body" value={'one\r\ntwo\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    insertNewlineAndIndent(view)
    expect(view.state.sliceDoc()).toBe('one\r\n\r\ntwo\r\n')
    expect(view.state.selection.main.head).toBe(4) // the start of the new, empty line 2
    typeInto(view, 'x', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('one\r\nx\r\ntwo\r\n')
    expect(view.state.selection.main.head).toBe(5)
    expect(view.state.doc.lines).toBe(4)
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('pasting "a\\nb" gives "a\\r\\nb" (the clipboard filter converts bare \\n before the split)', () => {
    const { container } = render(<Editor label="Body" value={'one\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: 0 } })
    pasteInto(view, 'a\nb')
    expect(view.state.sliceDoc()).toBe('a\r\nbone\r\n')
    expect(view.state.selection.main.head).toBe(3) // after "a\r\nb" (a break counts one position)
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('dropping text goes through CodeMirror’s drop handler and the clipboard filter: bare \\n become CRLF', () => {
    const { container } = render(<Editor label="Body" value={'one\r\ntwo\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    // The spy calls through; it records what CodeMirror's drop handler dispatched.
    const dispatch = vi.spyOn(view, 'dispatch')
    onTestFinished(() => dispatch.mockRestore())
    const userEvents = () => dispatch.mock.calls.map(([spec]) => (spec as { userEvent?: string }).userEvent)
    // At the start of line 2: "a\nb" arrives as "a\r\nb".
    expect(dropInto(view, 'a\nb', view.state.doc.line(2).from)).toBe(true)
    expect(view.state.sliceDoc()).toBe('one\r\na\r\nbtwo\r\n')
    // Mixed input: the CRLF stays one CRLF, the bare \n becomes CRLF, a lone \r is left as it is.
    expect(dropInto(view, 'x\r\ny\nz\rw', 0)).toBe(true)
    expect(view.state.sliceDoc()).toBe('x\r\ny\r\nz\rwone\r\na\r\nbtwo\r\n')
    expect(userEvents()).toEqual(['input.drop', 'input.drop'])
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('the browser sequence: End+X, Backspace at a line start, Delete at a line end, Enter+Y', () => {
    const { container } = render(<Editor label="Body" value={'aaa\r\nbbb\r\nccc\r\nddd\r\n'} onChange={() => {}} />)
    const view = editorView(container)
    // 1. End on line 1, type X.
    cursorLineEnd(view)
    typeInto(view, 'X', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('aaaX\r\nbbb\r\nccc\r\nddd\r\n')
    // 2. Backspace at the start of line 2.
    view.dispatch({ selection: { anchor: view.state.doc.line(2).from } })
    deleteCharBackward(view)
    expect(view.state.sliceDoc()).toBe('aaaXbbb\r\nccc\r\nddd\r\n')
    // 3. Delete at the end of line 1.
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    deleteCharForward(view)
    expect(view.state.sliceDoc()).toBe('aaaXbbbccc\r\nddd\r\n')
    // 4. Enter at the end of line 1, then Y on the new line.
    cursorLineEnd(view)
    insertNewlineAndIndent(view)
    typeInto(view, 'Y', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('aaaXbbbccc\r\nY\r\nddd\r\n')
    expect(view.state.selection.main.head).toBe(12)
    expect(view.state.doc.lines).toBe(4)
    expect(hasLoneCR(view.state.sliceDoc())).toBe(false)
    expect(hasLoneLF(view.state.sliceDoc())).toBe(false)
  })

  it('round-trips the bytes exactly with no edit and after an unrelated edit elsewhere', () => {
    const cases: [string, string][] = [
      // [text, expected lineBreak]
      ['a\r\nb\r\nc\r\n', '\r\n'],
      ['a\r\nb\nc\r\nd\r\n', '\r\n'], // mixed, mostly CRLF
      ['a\nb\r\nc\nd\n', '\n'], // mixed, mostly LF
      ['a\rb\nc\n', '\n'], // lone \r
      ['\ufeffa\r\nb\r\n', '\r\n'], // BOM
      ['\ufeffa\nb\n', '\n'], // BOM, LF
      ['a\r\nb', '\r\n'], // no final newline
      ['a\nb', '\n'], // no final newline
      ['no breaks', '\n'],
    ]
    for (const [text, sep] of cases) {
      const { container, unmount } = render(<Editor label="Body" value={text} onChange={() => {}} />)
      const view = editorView(container)
      expect(view.state.lineBreak, JSON.stringify(text)).toBe(sep)
      expect(view.state.sliceDoc(), JSON.stringify(text)).toBe(text)
      // An edit with no line break elsewhere in the doc: type Z at the very end.
      typeInto(view, 'Z')
      expect(view.state.sliceDoc(), JSON.stringify(text) + ' + Z').toBe(text + 'Z')
      unmount()
    }
  })
})

describe('LF documents keep LF on the same edits', () => {
  it('typing, Backspace, Delete, Enter and paste keep only \\n', () => {
    const { container } = render(<Editor label="Body" value={'aaa\nbbb\nccc\n'} onChange={() => {}} />)
    const view = editorView(container)
    expect(view.state.lineBreak).toBe('\n')
    cursorLineEnd(view)
    typeInto(view, 'X', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('aaaX\nbbb\nccc\n')
    view.dispatch({ selection: { anchor: view.state.doc.line(2).from } })
    deleteCharBackward(view)
    expect(view.state.sliceDoc()).toBe('aaaXbbb\nccc\n')
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    deleteCharForward(view)
    expect(view.state.sliceDoc()).toBe('aaaXbbbccc\n')
    cursorLineEnd(view)
    insertNewlineAndIndent(view)
    typeInto(view, 'Y', view.state.selection.main.head)
    expect(view.state.sliceDoc()).toBe('aaaXbbbccc\nY\n')
    // Paste on the empty last line (after the trailing break).
    view.dispatch({ selection: { anchor: view.state.doc.line(3).from } })
    pasteInto(view, 'a\nb')
    expect(view.state.sliceDoc()).toBe('aaaXbbbccc\nY\na\nb')
    expect(view.state.selection.main.head).toBe(view.state.doc.length)
    expect(view.state.sliceDoc()).not.toContain('\r')
    expect(view.state.doc.lines).toBe(4)
  })

  it('dropping text keeps it as it is: no \\r added', () => {
    const { container } = render(<Editor label="Body" value={'one\ntwo\n'} onChange={() => {}} />)
    const view = editorView(container)
    expect(dropInto(view, 'a\nb', view.state.doc.line(2).from)).toBe(true)
    expect(view.state.sliceDoc()).toBe('one\na\nbtwo\n')
    // Mixed input is inserted byte for byte: the filter leaves it alone, and the CRLF's \r stays at the end of
    // its line (the separator is '\n').
    expect(dropInto(view, 'x\r\ny', 0)).toBe(true)
    expect(view.state.sliceDoc()).toBe('x\r\nyone\na\nbtwo\n')
  })
})

describe('BOM', () => {
  it('Enter at the end of line 1 of a BOM-prefixed file does not indent the new line and keeps the BOM', () => {
    const { container } = render(<Editor label="Body" value={'\ufeff# Title\nBody\n'} onChange={() => {}} markdown />)
    const view = editorView(container)
    view.dispatch({ selection: { anchor: view.state.doc.line(1).to } })
    insertNewlineAndIndent(view)
    expect(view.state.sliceDoc()).toBe('\ufeff# Title\n\nBody\n')
    expect(view.state.selection.main.head).toBe(view.state.doc.line(2).from)
    expect(view.state.doc.line(2).text).toBe('')
    expect(view.state.doc.line(1).text.startsWith('\ufeff')).toBe(true)
  })
})

describe('Editor badges', () => {
  it('shows one line-ending badge (Mixed takes the place of CRLF) and a BOM badge, as they apply', () => {
    const { container, rerender } = render(<Editor label="Body" value={'a\nb'} onChange={() => {}} />)
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.queryByText('Mixed line endings')).toBeNull()
    expect(screen.queryByText('BOM')).toBeNull()

    // A document that is CRLF throughout.
    rerender(<Editor label="Body" value={'a\r\nb\r\n'} onChange={() => {}} />)
    expect(screen.getByText('CRLF')).toBeTruthy()
    expect(screen.queryByText('Mixed line endings')).toBeNull()
    expect(screen.queryByText('BOM')).toBeNull()

    // Mixed, mostly CRLF: Mixed instead of CRLF, new lines use CRLF.
    rerender(<Editor label="Body" value={'a\r\nb\nc\r\n'} onChange={() => {}} />)
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.getByText('Mixed line endings').getAttribute('title')).toBe(
      'This file uses both CRLF and LF line breaks; new lines use CRLF.',
    )

    // Mixed, mostly LF: Mixed instead of CRLF, new lines use LF.
    rerender(<Editor label="Body" value={'a\nb\r\nc\n'} onChange={() => {}} />)
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.getByText('Mixed line endings').getAttribute('title')).toBe(
      'This file uses both CRLF and LF line breaks; new lines use LF.',
    )

    // BOM is independent of the line-ending badge.
    rerender(<Editor label="Body" value={'\ufeffa\nb'} onChange={() => {}} />)
    expect(screen.getByText('BOM')).toBeTruthy()
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.queryByText('Mixed line endings')).toBeNull()

    rerender(<Editor label="Body" value={'\ufeffa\r\nb'} onChange={() => {}} />)
    expect(screen.getByText('CRLF')).toBeTruthy()
    expect(screen.getByText('BOM')).toBeTruthy()
    expect(screen.queryByText('Mixed line endings')).toBeNull()

    rerender(<Editor label="Body" value={'\ufeffa\r\nb\nc'} onChange={() => {}} />)
    expect(screen.queryByText('CRLF')).toBeNull()
    expect(screen.getByText('Mixed line endings')).toBeTruthy()
    expect(screen.getByText('BOM')).toBeTruthy()
    void container
  })
})

