import { EditorState } from '@codemirror/state'
import { render } from '@testing-library/react'
import { StrictMode } from 'react'
import { describe, expect, it, vi } from 'vitest'

import { DiffView } from '@/components/diff-view'
import { editorShadowRoots, editorView } from '@/test/editor'

import { Editor, editorExtensions } from './editor'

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
