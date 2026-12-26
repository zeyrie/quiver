import { describe, expect, it } from 'vitest'

import { nextPosition } from './positions'

const item = (slug: string, position: number) => ({ slug, position })

describe('nextPosition', () => {
  it('is 0 for an empty list, then the max plus 1000', () => {
    expect(nextPosition([])).toBe(0)
    expect(nextPosition([item('a', 0), item('b', 5000), item('c', 2000)])).toBe(6000)
  })

  it('is capped at 1,000,000', () => {
    expect(nextPosition([item('a', 1_000_000)])).toBe(1_000_000)
    expect(nextPosition([item('a', 999_500)])).toBe(1_000_000)
  })
})
