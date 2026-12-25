import { EditorState } from '@codemirror/state'
import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import { editorView } from '@/test/editor'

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
    const { getByLabelText } = render(<Editor label="Instructions body" value="x" onChange={() => {}} />)
    expect(getByLabelText('Instructions body')).toBeTruthy()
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
