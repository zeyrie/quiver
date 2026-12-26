// Upload helpers for the New skill page: a folder chosen with <input webkitdirectory> and a .tar.gz file. Pure:
// no React, no network, no DOM beyond the File objects' names.

export interface UploadFile {
  /** Path inside the skill: the first path component (the chosen folder's name) is stripped. */
  path: string
  /** The file's size in bytes, known without reading it. */
  size: number
  /**
   * The file's bytes: read when the folder is chosen for files included by default, and null for ignored ones
   * (`.DS_Store`, `__MACOSX/`), which aren't read unless the user includes them; `includedFiles` reads them then.
   */
  bytes: Uint8Array | null
  /** The chosen file, kept so an ignored file can be read if the user includes it. */
  file: File
  /** Included in the push unless unchecked. `.DS_Store` and `__MACOSX/` are left unchecked, never silently dropped. */
  include: boolean
}

export interface FolderUpload {
  folderName: string
  files: UploadFile[]
}

/** Whether a path inside a folder is noise to leave unchecked by default. */
export function isIgnoredUploadPath(path: string): boolean {
  if (path === '.DS_Store' || path.endsWith('/.DS_Store')) return true
  return path === '__MACOSX' || path.startsWith('__MACOSX/')
}

// The server's skill limits (docs/04-api.md#skills): 5 MB per file, 50 MB per skill, 1000 files. Checked before
// anything is read so a huge folder isn't loaded into memory only to be refused on upload; the server stays the
// authority.
export const MAX_FILE_BYTES = 5 * 1024 * 1024
export const MAX_SKILL_BYTES = 50 * 1024 * 1024
export const MAX_FILES = 1000

/**
 * Reads a chosen folder: `webkitRelativePath` is `my-skill/SKILL.md`; the first component is the folder's name
 * and is stripped. Every file is listed; ignored ones start unchecked and aren't read (their bytes are null).
 * Browsers can't read the executable bit, so every file starts 0644. Throws with a readable message, before
 * reading any file, when the folder breaks the server's limits.
 */
export async function filesFromFolder(fileList: FileList | File[]): Promise<FolderUpload> {
  const files = Array.from(fileList)
  // Paths and which files are included (ignored ones, such as .DS_Store and __MACOSX/, start unchecked) are known
  // before anything is read.
  let folderName = ''
  const planned = files.map((file) => {
    const relative = (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name
    const parts = relative.split('/').filter((p) => p !== '')
    if (parts.length > 1) {
      if (!folderName) folderName = parts[0]
      parts.shift()
    }
    const path = parts.join('/')
    return { file, path, include: !isIgnoredUploadPath(path) }
  })
  // Only the files that are uploaded count toward the limits; ignored ones don't.
  checkLimits(planned.filter((p) => p.include).map((p) => p.file))
  const out: UploadFile[] = []
  for (const p of planned) {
    const bytes = p.include ? new Uint8Array(await p.file.arrayBuffer()) : null
    out.push({ path: p.path, size: p.file.size, bytes, file: p.file, include: p.include })
  }
  out.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0))
  return { folderName, files: out }
}

/**
 * Throws with a readable message when the files to upload break the server's limits (docs/04-api.md#skills: 5 MB
 * per file, 50 MB per skill, 1000 files). It looks only at the sizes, so it runs before any file is read: a huge
 * folder isn't loaded into memory only to be refused. The server stays the authority.
 */
function checkLimits(files: { name: string; size: number }[]): void {
  if (files.length > MAX_FILES) throw new Error('More than 1000 files.')
  let total = 0
  for (const file of files) {
    if (file.size > MAX_FILE_BYTES) throw new Error(`A file is over 5 MB: ${file.name}.`)
    total += file.size
  }
  if (total > MAX_SKILL_BYTES) throw new Error('The skill is over 50 MB.')
}

/**
 * The paths and bytes of the files to push: the included ones, in list order. The included set is checked against
 * the server's limits first, since an ignored file the user included didn't count when the folder was chosen; then
 * such a file is read, the first time its bytes are needed. Its bytes aren't kept, so a retry after a failed
 * create reads it again.
 */
export async function includedFiles(files: UploadFile[]): Promise<{ path: string; bytes: Uint8Array }[]> {
  const included = files.filter((f) => f.include)
  checkLimits(included.map((f) => f.file))
  const out: { path: string; bytes: Uint8Array }[] = []
  for (const f of included) {
    let bytes = f.bytes
    if (!bytes) {
      try {
        bytes = new Uint8Array(await f.file.arrayBuffer())
      } catch (err) {
        // The browser refuses a read when the file changed or was removed after it was chosen.
        throw new Error(`Couldn't read ${f.path}. Choose the folder again.`, { cause: err })
      }
    }
    out.push({ path: f.path, bytes })
  }
  return out
}

/** A slug from a folder or file name: lower-case, other characters → '-', collapsed and trimmed, ≤ 64. */
export function slugFromName(name: string): string {
  let base = name
  if (base.toLowerCase().endsWith('.tar.gz')) base = base.slice(0, -'.tar.gz'.length)
  else if (base.toLowerCase().endsWith('.tgz')) base = base.slice(0, -'.tgz'.length)
  return base
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 64)
    .replace(/-+$/g, '')
}
