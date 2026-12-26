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
 * input (`input.type`), like a person's typing; the text is inserted as given (a lone '\n' in a doc whose line
 * separator is '\r\n' stays inside the line, as any character the user types would).
 */
export function typeInto(view: EditorView, text: string, at?: number) {
  const from = at ?? view.state.doc.length
  const insert = view.state.toText(text)
  // The cursor ends after what was typed, as when a person types.
  view.dispatch({ changes: { from, insert }, selection: { anchor: from + insert.length }, userEvent: 'input.type' })
}

/**
 * Pastes text the way the view's clipboard handler does (EditorView's doPaste/dropText): the state's
 * `clipboardInputFilter` facets transform the text first, then it is inserted as user input (`input.paste`).
 * Run that filter here so a paste into a '\r\n' document gets the same CRLF conversion the browser path does.
 */
export function pasteInto(view: EditorView, text: string, at = view.state.selection.main.head) {
  let filtered = text
  for (const filter of view.state.facet(EditorView.clipboardInputFilter)) {
    filtered = filter(filtered, view.state)
    if (!filtered) return
  }
  const insert = view.state.toText(filtered)
  // The cursor ends after the pasted text, as after a real paste.
  view.dispatch({ changes: { from: at, insert }, selection: { anchor: at + insert.length }, userEvent: 'input.paste' })
}

/**
 * Drops text into a view through CodeMirror's own `drop` handler: a `drop` event is dispatched on the content
 * element with a DataTransfer stand-in (jsdom has no DragEvent or DataTransfer), so the view's dropText runs the
 * state's `clipboardInputFilter` and dispatches the insert as `input.drop`, exactly as for a browser drop. jsdom
 * has no layout, so the drop position (CodeMirror reads it with posAtCoords from the event's coordinates) is given
 * here, and dropText's view.focus() is skipped (in a shadow root jsdom has no selection API, so CodeMirror falls
 * back to document.execCommand, which jsdom lacks); focus doesn't change what is inserted. Returns whether
 * CodeMirror handled the event (it calls preventDefault when it does).
 */
export function dropInto(view: EditorView, text: string, at: number): boolean {
  // Own properties shadow EditorView.prototype's posAtCoords and focus for this one drop.
  view.posAtCoords = (() => at) as EditorView['posAtCoords']
  view.focus = () => {}
  try {
    const event = new Event('drop', { bubbles: true, cancelable: true })
    Object.defineProperty(event, 'dataTransfer', {
      value: { files: [], types: ['text/plain'], getData: (type: string) => (/^text/i.test(type) ? text : '') },
    })
    view.contentDOM.dispatchEvent(event)
    return event.defaultPrevented
  } finally {
    Reflect.deleteProperty(view, 'posAtCoords')
    Reflect.deleteProperty(view, 'focus')
  }
}
