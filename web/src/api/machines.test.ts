import { describe, expect, it } from 'vitest'

import { normalizeUserCode } from './machines'

describe('normalizeUserCode', () => {
  it('uppercases and inserts a dash after 4 of 8 characters', () => {
    expect(normalizeUserCode('kxqm btrd')).toBe('KXQM-BTRD')
    expect(normalizeUserCode('kxqmbtrd')).toBe('KXQM-BTRD')
    expect(normalizeUserCode(' kxqm - btrd ')).toBe('KXQM-BTRD')
    expect(normalizeUserCode('KXQM-BTRD')).toBe('KXQM-BTRD')
  })
  it('leaves other lengths without a dash', () => {
    expect(normalizeUserCode('kxqm')).toBe('KXQM')
    expect(normalizeUserCode('')).toBe('')
  })
})
