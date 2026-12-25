import { describe, expect, it } from 'vitest'

import { ApiError } from '@/api/client'
import { needsNewSignIn } from './ui'

describe('needsNewSignIn', () => {
  it('is true when the sign-in in progress is gone', () => {
    expect(needsNewSignIn(new ApiError('sign_in_required', 401, 'sign in first'))).toBe(true)
    expect(needsNewSignIn(new ApiError('wrong_stage', 409, 'start again'))).toBe(true)
  })
  it('is false for a wrong code, which can be retried', () => {
    expect(needsNewSignIn(new ApiError('invalid_code', 401, 'wrong'))).toBe(false)
    expect(needsNewSignIn(new Error('network'))).toBe(false)
  })
})
