import { describe, expect, it } from 'vitest'

import { cleanCode, pathForStage, tokenFromHash } from './auth'

describe('pathForStage', () => {
  it('sends each stage to its page', () => {
    expect(pathForStage('none')).toBe('/auth/sign-in')
    expect(pathForStage('totp')).toBe('/auth/totp')
    expect(pathForStage('totp_setup')).toBe('/auth/totp-setup')
    expect(pathForStage('active')).toBe('/')
  })
})

describe('tokenFromHash', () => {
  it('reads the token from the fragment', () => {
    expect(tokenFromHash('#token=ABCDEF234567')).toBe('ABCDEF234567')
    expect(tokenFromHash('token=XYZ')).toBe('XYZ')
  })
  it('is empty without one', () => {
    expect(tokenFromHash('')).toBe('')
    expect(tokenFromHash('#other=1')).toBe('')
  })
})

describe('cleanCode', () => {
  it('drops spaces and dashes', () => {
    expect(cleanCode(' 123 456 ')).toBe('123456')
    expect(cleanCode('123-456')).toBe('123456')
  })
})
