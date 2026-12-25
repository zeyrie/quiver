// A skill draft: the pure model behind the file editor. No React, no network: the page loads bytes and calls
// these operations. Bytes are never rewritten: an unedited file is pushed as its original bytes (SKILL.md and
// its frontmatter included), and only edited or new files are encoded from their text.

import { decodeText, encodeText, toBase64 } from '@/lib/bytes'
import type { Mode, TreeEntry } from '@/lib/tree'

export interface DraftFile {
  path: string
  mode: Mode
  /** Original blob hash (64 hex), or undefined for a new file. */
  blob?: string
  /** Original bytes, once loaded. */
  original?: Uint8Array
  /** The edited text, or the text of a new file. Set only once edited or for a new file. */
  text?: string
  /** undefined until the bytes are loaded; true when they aren't UTF-8 text. */
  binary?: boolean
}

export interface PushFile {
  path: string
  content_base64: string
  mode: Mode
}

/** The files of a stored tree, as a draft with no bytes loaded yet. */
export function draftFromTree(entries: readonly TreeEntry[]): DraftFile[] {
  return entries.map((e) => ({ path: e.path, mode: e.mode, blob: e.blob }))
}

function replaceFile(draft: readonly DraftFile[], path: string, change: (file: DraftFile) => DraftFile): DraftFile[] {
  return draft.map((f) => (f.path === path ? change(f) : f))
}

/** Records the original bytes of a file and whether they are text (decoded) or binary. */
export function withOriginal(draft: readonly DraftFile[], path: string, bytes: Uint8Array): DraftFile[] {
  return replaceFile(draft, path, (f) => {
    const text = decodeText(bytes)
    // An edited file keeps its text; only the binary flag comes from the bytes.
    return { ...f, original: bytes, binary: text === null, text: text === null ? undefined : f.text }
  })
}

/** The text a file shows: its edited text, or the decoded original when it's text and not edited. */
export function fileText(file: DraftFile): string | null {
  if (file.text !== undefined) return file.text
  if (file.original && file.binary === false) return decodeText(file.original)
  return null
}

/** Sets a file's edited text. A binary file can't be edited: throws. */
export function setText(draft: readonly DraftFile[], path: string, text: string): DraftFile[] {
  return replaceFile(draft, path, (f) => {
    if (f.binary) throw new Error(`${path} is a binary file and can't be edited`)
    return { ...f, text }
  })
}

/** Adds a new 0644 text file. Throws when the path is already there. */
export function addFile(draft: readonly DraftFile[], path: string, text = ''): DraftFile[] {
  if (draft.some((f) => f.path === path)) throw new Error(`${path} already exists`)
  return [...draft, { path, mode: '0644', text, binary: false }]
}

/** Renames a file, keeping its bytes and mode. */
export function renamePath(draft: readonly DraftFile[], from: string, to: string): DraftFile[] {
  if (!draft.some((f) => f.path === from)) throw new Error(`${from} doesn't exist`)
  if (to !== from && draft.some((f) => f.path === to)) throw new Error(`${to} already exists`)
  return draft.map((f) => (f.path === from ? { ...f, path: to } : f))
}

/** Removes a file from the draft (the new version is pushed without it). */
export function deletePath(draft: readonly DraftFile[], path: string): DraftFile[] {
  return draft.filter((f) => f.path !== path)
}

/** Sets or clears the executable bit: 0755 or 0644. */
export function setExecutable(draft: readonly DraftFile[], path: string, on: boolean): DraftFile[] {
  return replaceFile(draft, path, (f) => ({ ...f, mode: on ? '0755' : '0644' }))
}

/**
 * A client-side check for a new or renamed path: a quick hint, never the authority. The server answers the
 * real 422. Rejects an empty path, a leading or trailing slash, empty segments, `.` or `..`, backslashes,
 * control characters, an existing path, and a file that would also be a folder.
 */
export function checkPath(path: string, existing: readonly string[]): string | null {
  if (path === '') return 'Enter a file path.'
  if (path.startsWith('/')) return "A path can't start with /."
  if (path.endsWith('/')) return "A path can't end with /."
  if (path.includes('\\')) return "A path can't contain a backslash."
  // Control characters, U+0000 to U+001F and U+007F.
  for (let i = 0; i < path.length; i++) {
    const code = path.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) return "A path can't contain control characters."
  }
  const segments = path.split('/')
  for (const segment of segments) {
    if (segment === '') return "A path can't have an empty segment."
    if (segment === '.' || segment === '..') return `A path can't contain ${segment}.`
  }
  if (existing.includes(path)) return `${path} already exists.`
  for (const other of existing) {
    if (other.startsWith(`${path}/`)) return `${path} is already a folder.`
    if (path.startsWith(`${other}/`)) return `${other} is a file, so a path can't be inside it.`
  }
  return null
}

/** Whether the draft differs from the tree it was made from: a path added or removed, a mode or content change. */
export function isDirty(draft: readonly DraftFile[], base: readonly TreeEntry[]): boolean {
  if (draft.length !== base.length) return true
  const byPath = new Map(base.map((e) => [e.path, e]))
  for (const f of draft) {
    const b = byPath.get(f.path)
    if (!b) return true
    if (b.mode !== f.mode) return true
    if (f.text !== undefined) {
      const originalText = f.original ? decodeText(f.original) : null
      if (originalText === null || f.text !== originalText) return true
    } else if (b.blob !== f.blob) {
      return true
    }
  }
  return false
}

/** How many unloaded blobs `dumpDraft` fetches at a time. */
export const LOAD_CONCURRENCY = 6

/**
 * The full contents of the draft as a push: every file, with its final bytes. Unloaded blobs are fetched in
 * parallel, at most `LOAD_CONCURRENCY` at a time, and the output keeps the draft's order.
 */
export async function dumpDraft(
  draft: readonly DraftFile[],
  load: (hex: string) => Promise<Uint8Array>,
): Promise<DraftFile[]> {
  const out: DraftFile[] = draft.map((f) => ({ ...f }))
  const missing: number[] = []
  out.forEach((f, i) => {
    if (f.text === undefined && !f.original && f.blob) missing.push(i)
  })
  let next = 0
  const worker = async () => {
    while (next < missing.length) {
      const i = missing[next++]
      out[i] = { ...out[i], original: await load(out[i].blob!) }
    }
  }
  await Promise.all(Array.from({ length: Math.min(LOAD_CONCURRENCY, missing.length) }, worker))
  return out
}

/**
 * The files to push: an unedited file is sent as its original bytes (loaded through `load` only when they
 * aren't in the draft yet), an edited or new file as the UTF-8 of its text. Frontmatter is never touched.
 */
export async function toPushFiles(
  draft: readonly DraftFile[],
  load: (hex: string) => Promise<Uint8Array>,
): Promise<PushFile[]> {
  const out: PushFile[] = []
  for (const f of draft) {
    let bytes: Uint8Array
    if (f.text !== undefined) {
      bytes = encodeText(f.text)
    } else if (f.original) {
      bytes = f.original
    } else if (f.blob) {
      bytes = await load(f.blob)
    } else {
      throw new Error(`${f.path} has no content`)
    }
    out.push({ path: f.path, content_base64: toBase64(bytes), mode: f.mode })
  }
  return out
}
