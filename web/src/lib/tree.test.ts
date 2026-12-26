import { describe, expect, it } from 'vitest'

import { diffTrees, fileTree, parseTree, type TreeEntry } from './tree'

const HEX = (c: string) => c.repeat(64)

const canonical = [
  { path: 'SKILL.md', mode: '0644', blob: HEX('a') },
  { path: 'scripts/run.sh', mode: '0755', blob: HEX('b') },
  { path: 'scripts/lib/util.sh', mode: '0644', blob: HEX('c') },
]

describe('parseTree', () => {
  it('parses canonical JSON', () => {
    const bytes = new TextEncoder().encode(JSON.stringify(canonical))
    expect(parseTree(bytes)).toEqual(canonical)
  })

  it('throws on a bad shape', () => {
    expect(() => parseTree(new TextEncoder().encode('{}'))).toThrow()
    expect(() => parseTree(new TextEncoder().encode('[{"path":"a","mode":"0777","blob":"' + HEX('a') + '"}]'))).toThrow()
    expect(() => parseTree(new TextEncoder().encode('[{"path":"a","mode":"0644","blob":"xyz"}]'))).toThrow()
    expect(() => parseTree(new TextEncoder().encode('not json'))).toThrow()
    expect(() => parseTree(new Uint8Array([0x00, 0x01]))).toThrow()
  })
})

describe('diffTrees', () => {
  it('reports added, removed, changed and mode-only entries, sorted by path', () => {
    const a: TreeEntry[] = [
      { path: 'SKILL.md', mode: '0644', blob: HEX('a') },
      { path: 'old.md', mode: '0644', blob: HEX('b') },
      { path: 'changed.md', mode: '0644', blob: HEX('c') },
      { path: 'run.sh', mode: '0644', blob: HEX('d') },
      { path: 'same.md', mode: '0644', blob: HEX('e') },
    ]
    const b: TreeEntry[] = [
      { path: 'SKILL.md', mode: '0644', blob: HEX('a') },
      { path: 'changed.md', mode: '0644', blob: HEX('f') },
      { path: 'run.sh', mode: '0755', blob: HEX('d') },
      { path: 'same.md', mode: '0644', blob: HEX('e') },
      { path: 'new.md', mode: '0644', blob: HEX('1') },
    ]
    expect(diffTrees(a, b).map((d) => [d.path, d.status])).toEqual([
      ['SKILL.md', 'same'],
      ['changed.md', 'changed'],
      ['new.md', 'added'],
      ['old.md', 'removed'],
      ['run.sh', 'mode'],
      ['same.md', 'same'],
    ])
    const changed = diffTrees(a, b).find((d) => d.path === 'changed.md')!
    expect(changed.a?.blob).toBe(HEX('c'))
    expect(changed.b?.blob).toBe(HEX('f'))
  })
})

describe('fileTree', () => {
  it('nests folders and puts folders first, then names in byte order', () => {
    const tree = fileTree([...canonical, { path: 'a.md' }, { path: 'Z.md' }, { path: 'docs/guide.md' }])
    // Byte order: 'S' (0x53) < 'Z' (0x5a) < 'a' (0x61).
    expect(tree.map((n) => n.name)).toEqual(['docs', 'scripts', 'SKILL.md', 'Z.md', 'a.md'])
    const scripts = tree.find((n) => n.name === 'scripts')!
    expect(scripts.folder).toBe(true)
    expect(scripts.children?.map((n) => n.name)).toEqual(['lib', 'run.sh'])
    expect(scripts.children?.[0].children?.map((n) => n.path)).toEqual(['scripts/lib/util.sh'])
  })
})
