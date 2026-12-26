import { describe, expect, it } from 'vitest'

import { crlfPasted, hasMixedLineEndings, lineBreakBadge, lineBreakStyle, lineSeparatorFor } from './line-breaks'

describe('lineBreakStyle', () => {
  it('is crlf when CRLF breaks are the majority, lf on ties and with no breaks', () => {
    expect(lineBreakStyle('a\r\nb\r\nc')).toBe('crlf')
    expect(lineBreakStyle('a\r\nb\r\nc\n')).toBe('crlf')
    expect(lineBreakStyle('a\nb\nc')).toBe('lf')
    expect(lineBreakStyle('a\r\nb\nc')).toBe('lf') // tie
    expect(lineBreakStyle('a\r\nb\nc\nd')).toBe('lf')
    expect(lineBreakStyle('no breaks')).toBe('lf')
    expect(lineBreakStyle('')).toBe('lf')
    // A lone \r is not a break.
    expect(lineBreakStyle('a\rb\nc')).toBe('lf')
  })
})

describe('lineSeparatorFor', () => {
  it('picks \\r\\n for a mostly-CRLF text and \\n otherwise', () => {
    expect(lineSeparatorFor('a\r\nb\r\n')).toBe('\r\n')
    expect(lineSeparatorFor('a\r\nb\r\nc\n')).toBe('\r\n')
    expect(lineSeparatorFor('a\nb\r\n')).toBe('\n')
    expect(lineSeparatorFor('a\nb')).toBe('\n')
    expect(lineSeparatorFor('a\rb')).toBe('\n')
  })
})

describe('hasMixedLineEndings', () => {
  it('is true only when both CRLF and bare LF breaks occur', () => {
    expect(hasMixedLineEndings('a\r\nb\nc')).toBe(true)
    expect(hasMixedLineEndings('a\r\nb\r\n')).toBe(false)
    expect(hasMixedLineEndings('a\nb\n')).toBe(false)
    expect(hasMixedLineEndings('a\rb')).toBe(false)
    expect(hasMixedLineEndings('a')).toBe(false)
  })
})

describe('crlfPasted', () => {
  it('turns bare \\n into \\r\\n and leaves \\n after \\r alone', () => {
    expect(crlfPasted('a\nb')).toBe('a\r\nb')
    expect(crlfPasted('a\r\nb')).toBe('a\r\nb')
    expect(crlfPasted('a\n\nb')).toBe('a\r\n\r\nb')
    expect(crlfPasted('no breaks')).toBe('no breaks')
    // A lone \r stays a character; a following \n is already after \r.
    expect(crlfPasted('a\rb')).toBe('a\rb')
  })
})

describe('lineBreakBadge', () => {
  it('shows one line-ending badge: Mixed takes the place of CRLF', () => {
    expect(lineBreakBadge('a\r\nb\r\n')).toEqual({ lineEnding: 'crlf', separator: '\r\n', bom: false })
    // Mostly CRLF with one bare LF: mixed, separator CRLF.
    expect(lineBreakBadge('a\r\nb\nc\r\n')).toEqual({ lineEnding: 'mixed', separator: '\r\n', bom: false })
    // Mostly LF with one CRLF: mixed, separator LF.
    expect(lineBreakBadge('a\nb\r\nc\n')).toEqual({ lineEnding: 'mixed', separator: '\n', bom: false })
    expect(lineBreakBadge('a\nb\n')).toEqual({ lineEnding: null, separator: '\n', bom: false })
    expect(lineBreakBadge('\ufeffa\r\nb\r\n')).toEqual({ lineEnding: 'crlf', separator: '\r\n', bom: true })
    expect(lineBreakBadge('\ufeffa\nb\n')).toEqual({ lineEnding: null, separator: '\n', bom: true })
  })
})
