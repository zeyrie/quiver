// A skill version's tree, as stored in its tree blob: a JSON array of `{path, mode, blob}`. `blob` is the
// 64-character hex SHA-256 of the file's bytes. This module is pure: no React, no network.

import { decodeText } from '@/lib/bytes'

export type Mode = '0644' | '0755'

export interface TreeEntry {
  path: string
  mode: Mode
  blob: string
}

const HEX64 = /^[0-9a-f]{64}$/

function isEntry(v: unknown): v is TreeEntry {
  if (typeof v !== 'object' || v === null) return false
  const e = v as Record<string, unknown>
  return (
    typeof e.path === 'string' &&
    e.path !== '' &&
    (e.mode === '0644' || e.mode === '0755') &&
    typeof e.blob === 'string' &&
    HEX64.test(e.blob)
  )
}

/** Parses a tree blob's bytes. Throws when the bytes aren't UTF-8 JSON of tree entries. */
export function parseTree(bytes: Uint8Array): TreeEntry[] {
  const text = decodeText(bytes)
  if (text === null) throw new Error('The tree isn’t UTF-8 JSON')
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    throw new Error('The tree isn’t valid JSON')
  }
  if (!Array.isArray(parsed) || !parsed.every(isEntry)) throw new Error('The tree has an unexpected shape')
  return parsed.map((e) => ({ path: e.path, mode: e.mode, blob: e.blob }))
}

/** Compare names by code point (UTF-8 byte order), not by locale. */
export function byteOrder(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}

export interface TreeNode {
  /** Folder name, or the full path for a file. */
  name: string
  /** Full path: the folder's path for folders, the file's path for files. */
  path: string
  folder: boolean
  children?: TreeNode[]
}

/**
 * Nested folders for display: folders first, then files, each sorted by byte order. A file at `a` and folder at
 * `a/` can't both exist in a stored tree.
 */
export function fileTree(entries: readonly { path: string }[]): TreeNode[] {
  interface MutableFolder {
    name: string
    path: string
    folder: true
    folders: Map<string, MutableFolder>
    files: TreeNode[]
  }
  const root: MutableFolder = { name: '', path: '', folder: true, folders: new Map(), files: [] }
  const sorted = entries.map((e) => e.path).sort(byteOrder)
  for (const path of sorted) {
    const parts = path.split('/')
    let folder = root
    for (let i = 0; i < parts.length - 1; i++) {
      const name = parts[i]
      let child = folder.folders.get(name)
      if (!child) {
        child = { name, path: parts.slice(0, i + 1).join('/'), folder: true, folders: new Map(), files: [] }
        folder.folders.set(name, child)
      }
      folder = child
    }
    folder.files.push({ name: parts[parts.length - 1], path, folder: false })
  }
  const finish = (f: MutableFolder): TreeNode[] => {
    const folders = [...f.folders.values()]
      .sort((x, y) => byteOrder(x.name, y.name))
      .map((child) => ({ name: child.name, path: child.path, folder: true, children: finish(child) }))
    const files = f.files.slice().sort((x, y) => byteOrder(x.name, y.name))
    return [...folders, ...files]
  }
  return finish(root)
}

export type DiffStatus = 'added' | 'removed' | 'changed' | 'mode' | 'same'

export interface TreeDiff {
  path: string
  status: DiffStatus
  a?: TreeEntry
  b?: TreeEntry
}

/** Compare two trees path by path, sorted by path. */
export function diffTrees(a: readonly TreeEntry[], b: readonly TreeEntry[]): TreeDiff[] {
  const left = new Map(a.map((e) => [e.path, e]))
  const right = new Map(b.map((e) => [e.path, e]))
  const paths = [...new Set([...left.keys(), ...right.keys()])].sort(byteOrder)
  return paths.map((path) => {
    const av = left.get(path)
    const bv = right.get(path)
    if (av && !bv) return { path, status: 'removed' as const, a: av }
    if (!av && bv) return { path, status: 'added' as const, b: bv }
    if (av && bv) {
      if (av.blob !== bv.blob) return { path, status: 'changed' as const, a: av, b: bv }
      if (av.mode !== bv.mode) return { path, status: 'mode' as const, a: av, b: bv }
    }
    return { path, status: 'same' as const, a: av, b: bv }
  })
}
