import { describe, expect, it } from 'vitest'

import type { ProfileItem } from '@/api/profiles'

import { effectiveItems, pickable } from './items'

function item(o: Partial<ProfileItem> & { kind: string; ref_id: string; ref_slug: string; mode: string }): ProfileItem {
  return {
    id: `id-${o.kind}-${o.ref_id}-${o.mode}`,
    ref_label: o.ref_label ?? o.ref_slug,
    pin: null as never,
    settings: {},
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  } as ProfileItem
}

const skillA = { kind: 'skill', ref_id: 's-a', ref_slug: 'alpha', mode: 'include' }
const skillB = { kind: 'skill', ref_id: 's-b', ref_slug: 'beta', mode: 'include' }
const skillC = { kind: 'skill', ref_id: 's-c', ref_slug: 'gamma', mode: 'include' }
const fragA = { kind: 'instruction_fragment', ref_id: 'f-a', ref_slug: 'rules', mode: 'include' }

describe('effectiveItems', () => {
  it('marks inherited, excluded and own rows, and an own include overrides the inherited one', () => {
    const parent = [item(skillA), item(skillB), item(fragA)]
    const own = [
      item({ ...skillB, mode: 'exclude' }),
      item(skillC),
      item({ ...fragA, mode: 'include', ref_label: 'Rules, pinned', pin: { version: 3 } as never }),
    ]
    const rows = effectiveItems(own, parent)
    expect(rows.map((r) => `${r.kind}:${r.ref_slug}:${r.state}`)).toEqual([
      'skill:alpha:inherited',
      'skill:beta:excluded',
      'skill:gamma:own',
      'instruction_fragment:rules:own',
    ])
    const rules = rows.find((r) => r.ref_slug === 'rules')!
    expect(rules.pin).toEqual({ version: 3 })
    expect(rules.item?.mode).toBe('include')
    expect(rows.find((r) => r.ref_slug === 'beta')!.item?.mode).toBe('exclude')
    // inheritedToo: true when the parent includes the same kind:ref_id.
    const inheritedToo = Object.fromEntries(rows.map((r) => [r.ref_slug, r.inheritedToo]))
    expect(inheritedToo).toEqual({ alpha: true, beta: true, gamma: false, rules: true })
  })

  it('an excluded inherited row is struck through: state excluded with the profile’s own exclude item', () => {
    const rows = effectiveItems([item({ ...fragA, mode: 'exclude' })], [item(fragA)])
    expect(rows.map((r) => `${r.ref_slug}:${r.state}`)).toEqual(['rules:excluded'])
    expect(rows[0].item?.mode).toBe('exclude')
    expect(rows[0].inheritedToo).toBe(true)
  })

  it('without a parent, own includes are own and own excludes are excluded, neither inherited too', () => {
    const rows = effectiveItems([item(skillA), item({ ...skillB, mode: 'exclude' })], [])
    expect(rows.map((r) => `${r.ref_slug}:${r.state}:${r.inheritedToo}`)).toEqual([
      'alpha:own:false',
      'beta:excluded:false',
    ])
  })

  it('an own include that overrides a parent include is own and inheritedToo', () => {
    const rows = effectiveItems([item(skillA)], [item(skillA)])
    expect(rows).toHaveLength(1)
    expect(rows[0].state).toBe('own')
    expect(rows[0].inheritedToo).toBe(true)
  })

  it('an inherited row keeps the parent’s pin and is inheritedToo', () => {
    const rows = effectiveItems([], [item({ ...fragA, pin: { version: 2 } as never })])
    expect(rows[0].state).toBe('inherited')
    expect(rows[0].inheritedToo).toBe(true)
    expect(rows[0].pin).toEqual({ version: 2 })
  })
})

describe('pickable', () => {
  const all = [
    { id: 's-a', slug: 'alpha', archived_at: undefined },
    { id: 's-b', slug: 'beta', archived_at: '2026-01-02T00:00:00Z' },
    { id: 's-c', slug: 'gamma', archived_at: undefined },
  ]
  it('leaves out archived skills and skills already in the own items', () => {
    const own = [item(skillA), item({ ...skillC, mode: 'exclude' })]
    expect(pickable(all, own, 'skill', (s) => !!s.archived_at).map((s) => s.slug)).toEqual([])
    const onlyA = [item(skillA)]
    expect(pickable(all, onlyA, 'skill', (s) => !!s.archived_at).map((s) => s.slug)).toEqual(['gamma'])
  })
  it('only considers items of the same kind', () => {
    const own = [item(skillA)]
    const frags = [
      { id: 's-a', slug: 'looks-like-a-skill-id' },
      { id: 'f-z', slug: 'zeta' },
    ]
    expect(pickable(frags, own, 'instruction_fragment').map((f) => f.slug)).toEqual(['looks-like-a-skill-id', 'zeta'])
  })
})
