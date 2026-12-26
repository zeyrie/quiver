import { describe, expect, it } from 'vitest'

import { decodeText, encodeText, formatBytes, fromBase64, toBase64, utf8Size } from './bytes'

describe('base64', () => {
  it('round-trips every byte value', () => {
    const all = new Uint8Array(256)
    for (let i = 0; i < 256; i++) all[i] = i
    expect(fromBase64(toBase64(all))).toEqual(all)
  })

  it('round-trips 100 KB of random bytes', () => {
    const data = new Uint8Array(100 * 1024)
    for (let i = 0; i < data.length; i++) data[i] = Math.floor(Math.random() * 256)
    expect(fromBase64(toBase64(data))).toEqual(data)
  })
})

describe('decodeText', () => {
  it('keeps a BOM so re-encoding gives the same bytes', () => {
    const bytes = new Uint8Array([0xef, 0xbb, 0xbf, 0x61])
    const text = decodeText(bytes)
    expect(text).toBe('\ufeffa')
    expect(Array.from(encodeText(text!))).toEqual([0xef, 0xbb, 0xbf, 0x61])
  })

  it('keeps CRLF, lone CR and trailing spaces exactly', () => {
    const text = 'a\r\nb  \rc\t\n\n'
    expect(decodeText(encodeText(text))).toBe(text)
  })

  it('returns null for invalid UTF-8', () => {
    expect(decodeText(new Uint8Array([0xc3, 0x28]))).toBeNull()
  })

  it('returns null for a NUL in the first 8000 bytes', () => {
    expect(decodeText(new Uint8Array([0x61, 0x00, 0x62]))).toBeNull()
    const late = new Uint8Array(9000)
    late.fill(0x61)
    late[8999] = 0
    expect(decodeText(late)).not.toBeNull()
  })
})

describe('utf8Size', () => {
  it('counts UTF-8 bytes', () => {
    expect(utf8Size('é')).toBe(2)
    expect(utf8Size('😀')).toBe(4)
    expect(utf8Size('abc')).toBe(3)
  })
})

describe('formatBytes', () => {
  it('uses binary units with one decimal', () => {
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(1536)).toBe('1.5 KiB')
    expect(formatBytes(2 * 1024 * 1024)).toBe('2.0 MiB')
  })
})
