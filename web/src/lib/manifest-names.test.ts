import { describe, expect, it } from 'vitest'

import { fragmentNames, shortHash } from './manifest-names'

const H = (c: string) => `sha256:${c.repeat(64)}`

describe('fragmentNames', () => {
  const fragments = [
    { slug: 'rules', title: 'House rules', current_version: 3, body_sha256: H('a') },
    { slug: 'style', title: 'Style guide', current_version: 1, body_sha256: H('b') },
  ]

  it('matches a current version by its body hash', () => {
    expect(fragmentNames([H('a'), H('b')], fragments, {})).toEqual([
      { hash: H('a'), slug: 'rules', title: 'House rules', version: 3, unknown: false },
      { hash: H('b'), slug: 'style', title: 'Style guide', version: 1, unknown: false },
    ])
  })

  it('matches an older version of a pinned fragment from the version list', () => {
    const versions = {
      rules: [
        { version: 3, body_sha256: H('a') },
        { version: 2, body_sha256: H('c') },
        { version: 1, body_sha256: H('d') },
      ],
    }
    expect(fragmentNames([H('c')], fragments, versions)).toEqual([
      { hash: H('c'), slug: 'rules', title: 'House rules', version: 2, unknown: false },
    ])
  })

  it('reports a hash that matches nothing as unknown, keeping order', () => {
    expect(fragmentNames([H('e'), H('b'), H('f')], fragments, {})).toEqual([
      { hash: H('e'), unknown: true },
      { hash: H('b'), slug: 'style', title: 'Style guide', version: 1, unknown: false },
      { hash: H('f'), unknown: true },
    ])
  })

  it('shortHash gives the first 12 hex digits', () => {
    expect(shortHash(H('a'))).toBe('a'.repeat(12))
  })
})
