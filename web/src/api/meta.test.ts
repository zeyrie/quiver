import { describe, expect, it } from 'vitest'

import { problemOf } from './client'
import { versionLabel } from './meta'

describe('versionLabel', () => {
  it('shows the commit when there is one', () => {
    expect(versionLabel({ version: '0.1.0', commit: '808c652' })).toBe('0.1.0 (808c652)')
  })
  it('leaves out an unknown commit', () => {
    expect(versionLabel({ version: 'dev', commit: 'none' })).toBe('dev')
  })
})

describe('problemOf', () => {
  it('reads code and detail from a problem', () => {
    const e = problemOf({ code: 'not_found', detail: 'no such API endpoint', status: 404, title: 'Not Found' }, 404)
    expect([e.code, e.status, e.message]).toEqual(['not_found', 404, 'no such API endpoint'])
  })
  it('copes with an answer that is not a problem', () => {
    expect(problemOf('<html>', 502).code).toBe('internal')
  })
})
