import { describe, expect, it } from 'vitest'

import { fromBase64 } from '@/lib/bytes'
import type { TreeEntry } from '@/lib/tree'

import {
  addFile,
  checkPath,
  deletePath,
  draftFromTree,
  dumpDraft,
  isDirty,
  LOAD_CONCURRENCY,
  renamePath,
  setExecutable,
  setText,
  toPushFiles,
  withOriginal,
  type DraftFile,
} from './skill-draft'

const HEX = (c: string) => c.repeat(64)
const textBytes = (s: string) => new TextEncoder().encode(s)

describe('toPushFiles', () => {
  it('sends an unedited SKILL.md as its original bytes: BOM, CRLF and trailing spaces untouched', async () => {
    const original = new Uint8Array([0xef, 0xbb, 0xbf, ...textBytes('---\r\nname: demo  \r\n---\r\nbody\r\n')])
    const tree: TreeEntry[] = [{ path: 'SKILL.md', mode: '0644', blob: HEX('a') }]
    let draft = draftFromTree(tree)
    draft = withOriginal(draft, 'SKILL.md', original)
    const loaded: string[] = []
    const out = await toPushFiles(draft, async (hex) => {
      loaded.push(hex)
      return original
    })
    expect(loaded).toEqual([])
    expect(out).toEqual([{ path: 'SKILL.md', mode: '0644', content_base64: btoa(String.fromCharCode(...original)) }])
    expect(Array.from(fromBase64(out[0].content_base64))).toEqual(Array.from(original))
  })

  it('sends an unedited binary unchanged, loading its bytes on demand', async () => {
    const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d])
    const tree: TreeEntry[] = [
      { path: 'SKILL.md', mode: '0644', blob: HEX('a') },
      { path: 'logo.png', mode: '0644', blob: HEX('b') },
    ]
    const draft = draftFromTree(tree)
    const loaded: string[] = []
    const out = await toPushFiles(draft, async (hex) => {
      loaded.push(hex)
      return hex === HEX('b') ? png : textBytes('x')
    })
    expect(loaded).toEqual([HEX('a'), HEX('b')])
    expect(Array.from(fromBase64(out[1].content_base64))).toEqual(Array.from(png))
  })

  it('sends an edited file as the UTF-8 of its text', async () => {
    const original = textBytes('x\r\n')
    let draft = draftFromTree([{ path: 'notes.md', mode: '0644', blob: HEX('c') }])
    draft = withOriginal(draft, 'notes.md', original)
    draft = setText(draft, 'notes.md', 'x\r\ny')
    const out = await toPushFiles(draft, async () => {
      throw new Error('load should not be called for an edited file')
    })
    expect(Array.from(fromBase64(out[0].content_base64))).toEqual(Array.from(textBytes('x\r\ny')))
  })

  it('keeps 0755 when unedited and when edited, and setExecutable(false) gives 0644', async () => {
    const bytes = textBytes('#!/bin/sh\n')
    let draft = draftFromTree([{ path: 'run.sh', mode: '0755', blob: HEX('d') }])
    draft = withOriginal(draft, 'run.sh', bytes)
    expect((await toPushFiles(draft, async () => bytes))[0].mode).toBe('0755')
    draft = setText(draft, 'run.sh', '#!/bin/sh\necho hi\n')
    expect((await toPushFiles(draft, async () => bytes))[0].mode).toBe('0755')
    draft = setExecutable(draft, 'run.sh', false)
    expect((await toPushFiles(draft, async () => bytes))[0].mode).toBe('0644')
  })

  it('calls load only for files whose bytes are not loaded yet', async () => {
    const a = textBytes('a')
    let draft = draftFromTree([
      { path: 'a.txt', mode: '0644', blob: HEX('1') },
      { path: 'b.txt', mode: '0644', blob: HEX('2') },
    ])
    draft = withOriginal(draft, 'a.txt', a)
    const loaded: string[] = []
    await toPushFiles(draft, async (hex) => {
      loaded.push(hex)
      return textBytes('b')
    })
    expect(loaded).toEqual([HEX('2')])
  })
})

describe('draft operations', () => {
  it('withOriginal marks binary files from their bytes, and setText throws on them', () => {
    let draft = draftFromTree([{ path: 'logo.png', mode: '0644', blob: HEX('b') }])
    expect(draft[0].binary).toBeUndefined()
    draft = withOriginal(draft, 'logo.png', new Uint8Array([0x89, 0x50, 0x00, 0x01]))
    expect(draft[0].binary).toBe(true)
    expect(() => setText(draft, 'logo.png', 'x')).toThrow()
  })

  it('rename keeps bytes and mode; delete leaves the file out; add creates a new 0644 text file', async () => {
    const bytes = textBytes('echo hi\n')
    let draft = draftFromTree([{ path: 'run.sh', mode: '0755', blob: HEX('d') }])
    draft = withOriginal(draft, 'run.sh', bytes)
    draft = renamePath(draft, 'run.sh', 'bin/run.sh')
    expect(draft).toEqual([{ path: 'bin/run.sh', mode: '0755', blob: HEX('d'), original: bytes, binary: false }])

    draft = addFile(draft, 'NEW.md', 'hello')
    expect(draft.find((f) => f.path === 'NEW.md')).toEqual({ path: 'NEW.md', mode: '0644', text: 'hello', binary: false })

    draft = deletePath(draft, 'bin/run.sh')
    expect(draft.map((f) => f.path)).toEqual(['NEW.md'])
  })
})

describe('checkPath', () => {
  const existing = ['SKILL.md', 'scripts/run.sh']
  it.each([
    ['', 'empty'],
    ['/a', 'leading slash'],
    ['a/', 'trailing slash'],
    ['a//b', 'empty segment'],
    ['a/../b', 'dot-dot'],
    ['./a', 'dot'],
    ['a\\b', 'backslash'],
    ['a\u0007b', 'control character'],
    ['SKILL.md', 'existing path'],
    ['scripts', 'file-vs-folder clash (a folder exists there)'],
    ['SKILL.md/x', 'a path inside a file'],
  ])('rejects %j (%s)', (path) => {
    expect(checkPath(path, existing)).not.toBeNull()
  })

  it('accepts a new path', () => {
    expect(checkPath('docs/guide.md', existing)).toBeNull()
  })
})

describe('isDirty', () => {
  const base: TreeEntry[] = [
    { path: 'SKILL.md', mode: '0644', blob: HEX('a') },
    { path: 'run.sh', mode: '0755', blob: HEX('b') },
  ]

  it('is false for the untouched tree and true for any change', () => {
    let draft: DraftFile[] = draftFromTree(base)
    expect(isDirty(draft, base)).toBe(false)
    draft = withOriginal(draft, 'SKILL.md', textBytes('x'))
    expect(isDirty(draft, base)).toBe(false)
    expect(isDirty(setExecutable(draft, 'run.sh', false), base)).toBe(true)
    expect(isDirty(setText(draft, 'SKILL.md', 'y'), base)).toBe(true)
    expect(isDirty(addFile(draft, 'new.md'), base)).toBe(true)
    expect(isDirty(deletePath(draft, 'run.sh'), base)).toBe(true)
  })

  it('text identical to the decoded original is not dirty; a new file is', () => {
    const text = 'hello\r\n'
    let draft = draftFromTree([{ path: 'SKILL.md', mode: '0644', blob: HEX('a') }])
    draft = withOriginal(draft, 'SKILL.md', textBytes(text))
    draft = setText(draft, 'SKILL.md', text)
    expect(isDirty(draft, base.slice(0, 1))).toBe(false)
    expect(isDirty(addFile(draftFromTree([]), 'new.md'), [])).toBe(true)
  })
})

describe('dumpDraft', () => {
  it('loads 10 unloaded files with at most 6 in flight at once, keeping the input order', async () => {
    const blobs = Array.from({ length: 10 }, (_, i) => (i + 1).toString(16).repeat(64))
    const draft = draftFromTree(blobs.map((blob, i) => ({ path: `f${String(i).padStart(2, '0')}.txt`, mode: '0644' as const, blob })))
    let inFlight = 0
    let mostInFlight = 0
    const loads: string[] = []
    const out = await dumpDraft(draft, async (hex) => {
      loads.push(hex)
      inFlight++
      mostInFlight = Math.max(mostInFlight, inFlight)
      // Yield to the event loop so the workers overlap.
      await new Promise((r) => setTimeout(r, 5))
      inFlight--
      return textBytes(`body of ${draft.find((f) => f.blob === hex)!.path}`)
    })
    expect(LOAD_CONCURRENCY).toBe(6)
    expect(mostInFlight).toBeLessThanOrEqual(6)
    expect(mostInFlight).toBeGreaterThan(1)
    expect(loads).toHaveLength(10)
    expect(out.map((f) => f.path)).toEqual(draft.map((f) => f.path))
    expect(out.map((f) => new TextDecoder().decode(f.original))).toEqual(
      draft.map((f) => `body of ${f.path}`),
    )
  })

  it('does not call load for files whose bytes are already loaded or edited', async () => {
    let draft = draftFromTree([
      { path: 'a.txt', mode: '0644', blob: HEX('1') },
      { path: 'b.txt', mode: '0644', blob: HEX('2') },
      { path: 'c.txt', mode: '0644', blob: HEX('3') },
    ])
    draft = withOriginal(draft, 'a.txt', textBytes('a'))
    draft = setText(draft, 'c.txt', 'edited')
    const loaded: string[] = []
    await dumpDraft(draft, async (hex) => {
      loaded.push(hex)
      return textBytes('b')
    })
    expect(loaded).toEqual([HEX('2')])
  })
})
