import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

export type SignInState = components['schemas']['SignInState']
export type Stage = SignInState['stage']
export type Me = components['schemas']['Me']
export type SessionInfo = components['schemas']['SessionInfo']
export type TOTPEnrollment = components['schemas']['TOTPEnrollment']

/** Where this browser is in signing in. Every sign-in step changes it, so it is never cached for long. */
export const signInStateQuery = queryOptions({
  queryKey: ['auth', 'state'],
  queryFn: () => answer(api.GET('/auth/state')),
  staleTime: 0,
})

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: () => answer(api.GET('/me')),
})

export const sessionsQuery = queryOptions({
  queryKey: ['sessions'],
  queryFn: () => answer(api.GET('/sessions')),
})

/** The page each sign-in stage continues on. */
export function pathForStage(stage: Stage): '/auth/sign-in' | '/auth/totp' | '/auth/totp-setup' | '/' {
  switch (stage) {
    case 'totp':
      return '/auth/totp'
    case 'totp_setup':
      return '/auth/totp-setup'
    case 'active':
      return '/'
    default:
      return '/auth/sign-in'
  }
}

/**
 * The token from a link's fragment ("#token=…"). Links carry it there so browsers never send it to the server or in a
 * Referer; the confirm page posts it when the person presses the button.
 */
export function tokenFromHash(hash: string): string {
  const params = new URLSearchParams(hash.startsWith('#') ? hash.slice(1) : hash)
  return params.get('token')?.trim() ?? ''
}

/** Removes spaces and dashes people type or paste with a code. */
export function cleanCode(code: string): string {
  return code.replace(/[\s-]/g, '')
}

export const requestMagicLink = (email: string) => answer(api.POST('/auth/magic-link', { body: { email } }))
export const confirmLink = (token: string) => answer(api.POST('/auth/magic-link/confirm', { body: { token } }))
export const verifyTOTP = (code: string) => answer(api.POST('/auth/totp', { body: { code: cleanCode(code) } }))
export const useRecoveryCode = (code: string) => answer(api.POST('/auth/recovery-code', { body: { code } }))
export const beginTOTPSetup = () => answer(api.POST('/auth/totp/setup'))
export const confirmTOTPSetup = (code: string) =>
  answer(api.POST('/auth/totp/setup/confirm', { body: { code: cleanCode(code) } }))
export const stepUp = (code: string) => answer(api.POST('/auth/step-up', { body: { code: cleanCode(code) } }))
export const signOut = () => answer(api.POST('/auth/sign-out'))
export const revokeSession = (id: string) => answer(api.DELETE('/sessions/{id}', { params: { path: { id } } }))
