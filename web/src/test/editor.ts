import { EditorView } from '@codemirror/view'

// CodeMirror is mounted inside a shadow root on every [data-editor-host] element (components/editor.tsx
// shadowMount), so its .cm-editor, .cm-mergeView and .cm-content live in the shadow tree, not the light DOM.
// These helpers find them there.

/** The shadow roots of all editor hosts inside container (Editor and DiffView). */
export function editorShadowRoots(container: ParentNode): ShadowRoot[] {
  return Array.from(container.querySelectorAll<HTMLElement>('[data-editor-host]'))
    .map((host) => host.shadowRoot)
    .filter((root): root is ShadowRoot => root !== null)
}

/** The first element matching selector inside an editor's shadow root, or null when none is mounted. */
export function queryEditor(container: ParentNode, selector: string): Element | null {
  for (const root of editorShadowRoots(container)) {
    const found = root.querySelector(selector)
    if (found) return found
  }
  return null
}

/** The CodeMirror view inside a rendered Editor or DiffView. */
export function editorView(container: ParentNode): EditorView {
  const dom = queryEditor(container, '.cm-editor')
  if (!dom) throw new Error('no .cm-editor in an editor shadow root')
  const view = EditorView.findFromDOM(dom as HTMLElement)
  if (!view) throw new Error('the .cm-editor has no EditorView')
  return view
}

/**
 * Types text into a view through a transaction, at the end of the doc unless a position is given. Tagged as user
 * input (`input.type`), so it goes through the same filters a person's typing does (such as CRLF on a CRLF doc).
 */
export function typeInto(view: EditorView, text: string, at?: number) {
  view.dispatch({ changes: { from: at ?? view.state.doc.length, insert: text }, userEvent: 'input.type' })
}
