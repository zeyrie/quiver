import { afterEach, describe, expect, it, vi } from 'vitest'

import { bytes, mockApi, problem } from '@/test/fetch'

import { fetchBlob, hexOf } from './blobs'
import { ApiError } from './client'
import { saveInstructionVersion } from './instructions'

afterEach(() => vi.unstubAllGlobals())

const HEX = 'ab'.repeat(32)

describe('saveInstructionVersion', () => {
  it('posts the body exactly as typed, with base_version and no message when the note is empty', async () => {
    const body = '\ufeffa\r\nb\rc  \u00a0no-newline'
    const mock = mockApi({
      'POST /api/v1/instructions/:slug/versions': () =>
        new Response(JSON.stringify({ version: { id: 'v3', version: 3, body_sha256: `sha256:${HEX}`, message: '', created_at: '2026-01-01T00:00:00Z' } }), {
          status: 201,
          headers: { 'Content-Type': 'application/json' },
        }),
    })
    const version = await saveInstructionVersion('rules', { body, message: '', baseVersion: 2 })
    expect(version.version).toBe(3)
    expect(mock.calls).toHaveLength(1)
    const sent = JSON.parse(mock.calls[0].text)
    expect(sent.body === body).toBe(true)
    expect(sent.base_version).toBe(2)
    expect('message' in sent).toBe(false)
  })

  it('sends the note when there is one', async () => {
    const mock = mockApi({
      'POST /api/v1/instructions/:slug/versions': () =>
        new Response(JSON.stringify({ version: { id: 'v2', version: 2, body_sha256: `sha256:${HEX}`, message: 'note', created_at: '2026-01-01T00:00:00Z' } }), {
          status: 201,
          headers: { 'Content-Type': 'application/json' },
        }),
    })
    await saveInstructionVersion('rules', { body: 'x', message: 'note', baseVersion: 1 })
    expect(JSON.parse(mock.calls[0].text).message).toBe('note')
  })

  it('rejects a 409 stale_version with ApiError.code stale_version', async () => {
    mockApi({
      'POST /api/v1/instructions/:slug/versions': () =>
        problem(409, 'stale_version', 'base_version 1 is stale; the current version of "rules" is 2'),
    })
    const err = await saveInstructionVersion('rules', { body: 'mine', message: '', baseVersion: 1 }).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).code).toBe('stale_version')
    expect((err as ApiError).status).toBe(409)
  })
})

describe('blobs', () => {
  it('hexOf strips sha256: and rejects anything that is not 64 lower-case hex', () => {
    expect(hexOf(`sha256:${HEX}`)).toBe(HEX)
    expect(hexOf(HEX)).toBe(HEX)
    expect(() => hexOf('sha256:ABC')).toThrow()
    expect(() => hexOf('sha256:' + 'AB'.repeat(32))).toThrow()
    expect(() => hexOf('ab')).toThrow()
  })

  it('fetchBlob requests /api/v1/blobs/<hex> and returns the exact bytes', async () => {
    const raw = new Uint8Array([0xef, 0xbb, 0xbf, 0x00, 0xff, 0x0d, 0x0a])
    const mock = mockApi({ 'GET /api/v1/blobs/:sha256': () => bytes(raw) })
    const got = await fetchBlob(`sha256:${HEX}`)
    expect(mock.calls[0].path).toBe(`/api/v1/blobs/${HEX}`)
    expect(Array.from(got)).toEqual(Array.from(raw))
    expect(got).toBeInstanceOf(Uint8Array)
  })
})
