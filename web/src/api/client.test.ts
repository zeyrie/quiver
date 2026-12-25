import { afterEach, describe, expect, it, vi } from 'vitest'

import { mockApi } from '@/test/fetch'

// Imported before any fetch stub: the client must look up globalThis.fetch late so tests can stub it after load.
import { ApiError, answer, api } from './client'

afterEach(() => vi.unstubAllGlobals())

describe('api client', () => {
  it('uses a fetch stubbed after the module loaded', async () => {
    const mock = mockApi({ 'GET /api/v1/meta': () => new Response(JSON.stringify({ version: '9.9.9', commit: 'none' })) })
    await expect(answer(api.GET('/meta'))).resolves.toEqual({ version: '9.9.9', commit: 'none' })
    expect(mock.calls).toHaveLength(1)
    expect(mock.calls[0].path).toBe('/api/v1/meta')
  })

  it('turns a problem+json answer into an ApiError with code and status', async () => {
    vi.stubGlobal('fetch', async () =>
      new Response(JSON.stringify({ status: 409, code: 'stale_version', detail: 'base is stale' }), {
        status: 409,
        headers: { 'Content-Type': 'application/problem+json' },
      }),
    )
    const err = await answer(api.GET('/meta')).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).code).toBe('stale_version')
    expect((err as ApiError).status).toBe(409)
    expect((err as ApiError).message).toBe('base is stale')
  })
})
