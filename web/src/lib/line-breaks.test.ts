import { describe, expect, it } from 'vitest'

import { crlfFixes, lineBreakStyle } from './line-breaks'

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

describe('crlfFixes', () => {
  it('puts a \\r before each bare \\n, leaving \\n after \\r alone', () => {
    expect(crlfFixes([{ from: 3, text: 'x\ny' }], 'crlf')).toEqual([{ pos: 4, insert: '\r' }])
    expect(crlfFixes([{ from: 3, text: 'x\r\ny' }], 'crlf')).toEqual([])
    expect(crlfFixes([{ from: 3, text: 'a\n\nb' }], 'crlf')).toEqual([
      { pos: 4, insert: '\r' },
      { pos: 5, insert: '\r' },
    ])
  })

  it('leaves a \\n that follows a \\r already in the document alone', () => {
    expect(crlfFixes([{ from: 3, text: '\n', afterCR: true }], 'crlf')).toEqual([])
    expect(crlfFixes([{ from: 3, text: '\nx', afterCR: false }], 'crlf')).toEqual([{ pos: 3, insert: '\r' }])
  })

  it('puts a \\r before an existing \\n that the insertion separated from its \\r', () => {
    // Enter at the end of a CRLF line: the insert sits between the \r and the \n, so only the new \n is fixed
    // before it; the old \n gets a \r before it.
    expect(crlfFixes([{ from: 4, text: '\n', afterCR: true, splitsCRLFAfter: true }], 'crlf')).toEqual([
      { pos: 5, insert: '\r' },
    ])
    expect(crlfFixes([{ from: 3, text: '\n', afterCR: false, splitsCRLFAfter: true }], 'crlf')).toEqual([
      { pos: 3, insert: '\r' },
      { pos: 4, insert: '\r' },
    ])
  })

  it('does nothing for an lf document', () => {
    expect(crlfFixes([{ from: 0, text: '\n' }], 'lf')).toEqual([])
    expect(crlfFixes([{ from: 0, text: '\n', splitsCRLFAfter: true }], 'lf')).toEqual([])
  })
})
