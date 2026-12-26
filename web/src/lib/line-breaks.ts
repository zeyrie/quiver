// Line breaks of text in the editor. The editor chooses CodeMirror's line separator per document from
// lineBreakStyle: '\r\n' for a document whose breaks are mostly CRLF, '\n' otherwise. Under '\r\n' a line break
// is one CRLF (End, Backspace, Delete and Enter treat it as a single break), and a lone '\n' or '\r' stays inside
// a line as an ordinary character, so text round-trips byte for byte.

export type LineBreakStyle = 'crlf' | 'lf'

export type LineSeparator = '\r\n' | '\n'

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

/** The CodeMirror line separator for a text: '\r\n' when its breaks are mostly CRLF, else '\n'. */
export function lineSeparatorFor(text: string): LineSeparator {
  return lineBreakStyle(text) === 'crlf' ? '\r\n' : '\n'
}

/** Whether the text has both CRLF breaks and bare LF breaks (one scan). */
export function hasMixedLineEndings(text: string): boolean {
  let crlf = false
  let lf = false
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) !== 10) continue
    if (i > 0 && text.charCodeAt(i - 1) === 13) crlf = true
    else lf = true
    if (crlf && lf) return true
  }
  return false
}

/**
 * Pasted or dropped text for a document whose separator is '\r\n': CodeMirror splits the inserted string on the
 * document's line separator only, so a bare '\n' in pasted text would stay inside a line. Turn every `\n` not
 * already preceded by `\r` into `\r\n`. An LF document takes pasted text as it is.
 */
export function crlfPasted(text: string): string {
  if (!text.includes('\n')) return text
  let out = ''
  let prev = ''
  for (const ch of text) {
    if (ch === '\n' && prev !== '\r') out += '\r'
    out += ch
    prev = ch
  }
  return out
}

export interface LineBreakBadge {
  /** 'mixed' when the text has both CRLF and LF breaks, 'crlf' when its breaks are all CRLF, null otherwise. */
  lineEnding: 'mixed' | 'crlf' | null
  /** The line separator the editor uses for this text ('\r\n' when mostly CRLF). */
  separator: LineSeparator
  bom: boolean
}

/**
 * What the editor's badge row shows for a text. Computed when the text is loaded or reset (never per render):
 * the separator and one scan for the line-ending badge, and the BOM from the first character. There is one
 * line-ending badge, never two: Mixed takes the place of CRLF.
 */
export function lineBreakBadge(text: string): LineBreakBadge {
  const separator = lineSeparatorFor(text)
  const lineEnding = hasMixedLineEndings(text) ? 'mixed' : separator === '\r\n' ? 'crlf' : null
  return { lineEnding, separator, bom: text.startsWith('\ufeff') }
}
