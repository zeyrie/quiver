import { describe, expect, it } from 'vitest'

import { nextPosition, reorder } from './positions'

const item = (slug: string, position: number) => ({ slug, position })

describe('reorder', () => {
  it('moves to the top when there is room before the first, changing only the moved item', () => {
    // Going before the first is neighbour - 1000 when that stays within ±1,000,000.
    const list = [item('a', 1000), item('b', 2000), item('c', 3000)]
    expect(reorder(list, 2, 0)).toEqual([item('c', 0)])
    // All positions 0: -1000 is still within the bounds, so only the moved item changes.
    expect(reorder([item('a', 0), item('b', 0), item('c', 0)], 2, 0)).toEqual([item('c', -1000)])
  })

  it('renumbers when there is no room between the new neighbours, returning only the changed items', () => {
    // Between 0 and 0 there is no integer strictly between, so the list becomes 0, 1000, 2000 in the new order.
    const list = [item('a', 0), item('b', 0), item('c', 0)]
    // Move c between a and b: a stays 0, c becomes 1000, b becomes 2000.
    expect(reorder(list, 2, 1)).toEqual([item('c', 1000), item('b', 2000)])
    // Moving an item to the same place changes nothing.
    expect(reorder(list, 1, 1)).toEqual([])
  })

  it('gives the moved item a position between its new neighbours when there is a gap', () => {
    const list = [item('a', 0), item('b', 1000), item('c', 2000)]
    const changes = reorder(list, 2, 1)
    expect(changes).toHaveLength(1)
    expect(changes[0].slug).toBe('c')
    expect(changes[0].position).toBeGreaterThan(0)
    expect(changes[0].position).toBeLessThan(1000)
  })

  it('moves to the end without touching the others', () => {
    const list = [item('a', 0), item('b', 1000), item('c', 2000)]
    expect(reorder(list, 0, 2)).toEqual([item('a', 3000)])
  })

  it('keeps every position within the bounds and renumbers at the cap', () => {
    // At 1,000,000 there is no room after the last: renumbering starts at 0 again.
    const end = reorder([item('a', 1_000_000), item('b', 1_000_000)], 0, 1)
    expect(end).toEqual([item('b', 0), item('a', 1000)])
    // At the low end, moving to the top renumbers instead of going past -1,000,000.
    const low = reorder([item('a', -1_000_000), item('b', -500_000)], 1, 0)
    expect(low).toEqual([item('b', 0), item('a', 1000)])
    for (const change of [...end, ...low]) {
      expect(change.position).toBeGreaterThanOrEqual(-1_000_000)
      expect(change.position).toBeLessThanOrEqual(1_000_000)
    }
  })
})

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
