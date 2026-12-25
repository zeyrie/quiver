// Upload helpers for the New skill page: a folder chosen with <input webkitdirectory> and a .tar.gz file. Pure:
// no React, no network, no DOM beyond the File objects' names.

export interface UploadFile {
  /** Path inside the skill: the first path component (the chosen folder's name) is stripped. */
  path: string
  bytes: Uint8Array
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

/**
 * Reads a chosen folder: `webkitRelativePath` is `my-skill/SKILL.md`; the first component is the folder's name
 * and is stripped. Every file is listed; ignored ones start unchecked. Browsers can't read the executable bit,
 * so every file starts 0644.
 */
export async function filesFromFolder(fileList: FileList | File[]): Promise<FolderUpload> {
  const files = Array.from(fileList)
  const out: UploadFile[] = []
  let folderName = ''
  for (const file of files) {
    const relative = (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name
    const parts = relative.split('/').filter((p) => p !== '')
    if (parts.length > 1) {
      if (!folderName) folderName = parts[0]
      parts.shift()
    }
    const path = parts.join('/')
    const bytes = new Uint8Array(await file.arrayBuffer())
    out.push({ path, bytes, include: !isIgnoredUploadPath(path) })
  }
  out.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0))
  return { folderName, files: out }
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
