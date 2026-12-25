// Line breaks of text edited in the editor. The editor keeps `lineSeparator: '\n'` (so a '\r' stays in the text
// and text is saved byte for byte); a file written with CRLF keeps CRLF when the user presses Enter or pastes: a
// user-input transaction that inserts a bare '\n' into a CRLF document gets '\r' before it. A document that uses
// LF stays LF, and programmatic changes (loading another version, an external reset) are never rewritten.

export type LineBreakStyle = 'crlf' | 'lf'

/**
 * The document's line-break style by majority: 'crlf' when it has more `\r\n` breaks than lone `\n` breaks,
 * 'lf' otherwise (ties, and text without any break, are 'lf').
 */
export function lineBreakStyle(text: string): LineBreakStyle {
  let crlf = 0
  let lf = 0
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) !== 10) continue
    if (i > 0 && text.charCodeAt(i - 1) === 13) crlf++
    else lf++
  }
  return crlf > lf ? 'crlf' : 'lf'
}

/** One range a transaction inserted: where its text sits in the document after it, and what surrounds it. */
export interface InsertedPart {
  /** Position of the inserted text in the document after the transaction. */
  from: number
  /** The text inserted (line breaks as '\n'). */
  text: string
  /** The character just before `from` (after the transaction) is `\r`, so a leading `\n` already follows `\r`. */
  afterCR?: boolean
  /**
   * The character just after the inserted text (after the transaction) is an existing `\n` whose `\r` the change
   * removed or came between (Enter at the end of a CRLF line inserts between the `\r` and the `\n`): the inserted
   * text must end with `\r` so that `\n` still has its `\r`.
   */
  splitsCRLFAfter?: boolean
}

/**
 * Where to add `\r` in the document after a user-input transaction so every line break it created is `\r\n`:
 * before each bare `\n` of the inserted text, and before an existing `\n` that an insertion separated from its
 * `\r`. Empty when `style` is 'lf' or nothing needs fixing.
 */
export function crlfFixes(parts: readonly InsertedPart[], style: LineBreakStyle): { pos: number; insert: string }[] {
  if (style !== 'crlf') return []
  const fixes: { pos: number; insert: string }[] = []
  for (const part of parts) {
    if (part.text === '' && !part.splitsCRLFAfter) continue
    let prevCR = !!part.afterCR
    let pos = part.from
    for (const ch of part.text) {
      if (ch === '\n' && !prevCR) fixes.push({ pos, insert: '\r' })
      prevCR = ch === '\r'
      pos++
    }
    if (part.splitsCRLFAfter && !prevCR) fixes.push({ pos, insert: '\r' })
  }
  return fixes
}
