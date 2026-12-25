import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  afterSignInPath,
  forgetDeviceCode,
  forgetGrantCode,
  normalizeUserCode,
  pendingDeviceCode,
  pendingGrantCode,
  rememberDeviceCode,
  rememberGrantCode,
} from './machines'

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

describe('remembered device code', () => {
  beforeEach(() => {
    const items = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => items.get(k) ?? null,
      setItem: (k: string, v: string) => void items.set(k, v),
      removeItem: (k: string) => void items.delete(k),
    })
  })
  afterEach(() => vi.unstubAllGlobals())

  it('survives signing in for 10 minutes, then is gone', () => {
    expect(pendingDeviceCode()).toBeNull()
    expect(afterSignInPath()).toBe('/')
    rememberDeviceCode('KXQM-BTRD', 1_000)
    expect(pendingDeviceCode(1_000 + 9 * 60_000)).toBe('KXQM-BTRD')
    expect(pendingDeviceCode(1_000 + 10 * 60_000)).toBeNull()
    expect(localStorage.getItem('quiver.device-code')).toBeNull()
  })
  it('sends the person back to the device page while one waits', () => {
    rememberDeviceCode('KXQM-BTRD')
    expect(afterSignInPath()).toBe('/auth/device')
    forgetDeviceCode()
    expect(afterSignInPath()).toBe('/')
  })
  it('ignores junk', () => {
    localStorage.setItem('quiver.device-code', '{not json')
    expect(pendingDeviceCode()).toBeNull()
  })

  it('keeps a grant code across signing in, separately from device codes', () => {
    rememberGrantCode('GRNT-CODE', 1_000)
    expect(pendingDeviceCode(1_000)).toBeNull()
    expect(pendingGrantCode(1_000 + 9 * 60_000)).toBe('GRNT-CODE')
    expect(pendingGrantCode(1_000 + 10 * 60_000)).toBeNull()
  })

  it('sends the person back to the grant page while one waits', () => {
    rememberGrantCode('GRNT-CODE')
    expect(afterSignInPath()).toBe('/auth/grant')
    forgetGrantCode()
    expect(afterSignInPath()).toBe('/')
  })
})
