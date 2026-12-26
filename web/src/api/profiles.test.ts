import { afterEach, describe, expect, it, vi } from 'vitest'

import { json, mockApi, problem } from '@/test/fetch'

import { replaceItems, toItemInput } from './profiles'

afterEach(() => vi.unstubAllGlobals())

const item = {
  id: '00000000-0000-0000-0000-0000000000a1',
  kind: 'skill',
  ref_id: '00000000-0000-0000-0000-0000000000b1',
  ref_slug: 'example-skill',
  ref_label: 'Does a thing',
  mode: 'include',
  pin: { version: 2 },
  settings: {},
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
} as const

describe('toItemInput', () => {
  it('keeps pin and settings exactly as the server sent them', () => {
    expect(toItemInput(item as never)).toEqual({
      kind: 'skill',
      ref_id: '00000000-0000-0000-0000-0000000000b1',
      mode: 'include',
      pin: { version: 2 },
      settings: {},
    })
  })

  it('an unpinned item (pin null at runtime) sends no pin key', () => {
    const unpinned = { ...item, pin: null, settings: { opt: true } }
    const out = toItemInput(unpinned as never)
    expect('pin' in out).toBe(false)
    expect(out.settings).toEqual({ opt: true })
  })
})

describe('replaceItems', () => {
  it('sends base_revision and the full item list', () => {
    const mock = mockApi({
      'PUT /api/v1/profiles/:slug/items': ({ json: read }) => json({ revision: (read().base_revision as number) + 1, items: [] }),
    })
    return replaceItems('personal', 4, [
      { kind: 'skill', ref_id: 'b1', mode: 'include', pin: { version: 2 }, settings: {} },
      { kind: 'instruction_fragment', ref_id: 'f1', mode: 'exclude', settings: {} },
    ]).then((res) => {
      expect(res.revision).toBe(5)
      const put = mock.calls.find((c) => c.method === 'PUT')
      expect(put?.path).toBe('/api/v1/profiles/personal/items')
      expect(JSON.parse(put!.text)).toEqual({
        base_revision: 4,
        items: [
          { kind: 'skill', ref_id: 'b1', mode: 'include', pin: { version: 2 }, settings: {} },
          { kind: 'instruction_fragment', ref_id: 'f1', mode: 'exclude', settings: {} },
        ],
      })
    })
  })

  it('rejects with the ApiError code on 409 stale_revision', async () => {
    mockApi({
      'PUT /api/v1/profiles/:slug/items': () => problem(409, 'stale_revision', 'profile "personal" is at revision 5'),
    })
    await expect(replaceItems('personal', 4, [])).rejects.toMatchObject({ code: 'stale_revision', status: 409 })
  })
})
