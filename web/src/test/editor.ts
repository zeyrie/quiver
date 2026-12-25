import { EditorView } from '@codemirror/view'

/** The CodeMirror view inside a rendered Editor or DiffView. */
export function editorView(container: HTMLElement): EditorView {
  const dom = container.querySelector('.cm-editor')
  if (!dom) throw new Error('no .cm-editor in the container')
  const view = EditorView.findFromDOM(dom as HTMLElement)
  if (!view) throw new Error('the .cm-editor has no EditorView')
  return view
}

/** Types text into a view through a transaction, at the end of the doc unless a position is given. */
export function typeInto(view: EditorView, text: string, at?: number) {
  view.dispatch({ changes: { from: at ?? view.state.doc.length, insert: text } })
}
