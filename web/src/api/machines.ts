import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

export type Enrollment = components['schemas']['Enrollment']
export type MachineInfo = components['schemas']['MachineInfo']
export type Profile = components['schemas']['ProfileResponse']

export const enrollmentsQuery = queryOptions({
  queryKey: ['enrollments'],
  queryFn: async () => (await answer(api.GET('/enrollments'))).enrollments ?? [],
})

export const machinesQuery = queryOptions({
  queryKey: ['machines'],
  queryFn: async () => (await answer(api.GET('/machines'))).machines,
})

export const profilesQuery = queryOptions({
  queryKey: ['profiles'],
  queryFn: async () => (await answer(api.GET('/profiles'))).profiles ?? [],
})

/** The code as the CLI shows it: uppercase, no spaces or dashes, with one dash after the first 4 of 8 characters. */
export function normalizeUserCode(input: string): string {
  const code = input.toUpperCase().replace(/[\s-]/g, '')
  return code.length === 8 ? `${code.slice(0, 4)}-${code.slice(4)}` : code
}

// A device code (or a grant code, for `quiver import`) opened before signing in waits here while the person signs
// in. The sign-in link from the email usually opens in a new tab, so this is localStorage rather than
// sessionStorage; it lives only as long as the code (10 minutes) and is removed as soon as its page takes it.
type CodeKind = 'device' | 'grant'
const pendingKeys: Record<CodeKind, string> = { device: 'quiver.device-code', grant: 'quiver.grant-code' }
const pendingLifetimeMs = 10 * 60 * 1000

function rememberCode(kind: CodeKind, code: string, now: number) {
  try {
    localStorage.setItem(pendingKeys[kind], JSON.stringify({ code, until: now + pendingLifetimeMs }))
  } catch {
    // Storage unavailable: the person types the code again after signing in.
  }
}

function pendingCode(kind: CodeKind, now: number): string | null {
  try {
    const raw = localStorage.getItem(pendingKeys[kind])
    if (!raw) return null
    const v = JSON.parse(raw) as { code?: unknown; until?: unknown }
    if (typeof v.code === 'string' && typeof v.until === 'number' && now < v.until) return v.code
    localStorage.removeItem(pendingKeys[kind])
  } catch {
    // Unreadable: treat as none.
  }
  return null
}

function forgetCode(kind: CodeKind) {
  try {
    localStorage.removeItem(pendingKeys[kind])
  } catch {
    // Nothing to do.
  }
}

export const rememberDeviceCode = (code: string, now = Date.now()) => rememberCode('device', code, now)
/** The remembered device code, if it hasn't expired. */
export const pendingDeviceCode = (now = Date.now()) => pendingCode('device', now)
export const forgetDeviceCode = () => forgetCode('device')

export const rememberGrantCode = (code: string, now = Date.now()) => rememberCode('grant', code, now)
/** The remembered grant code, if it hasn't expired. */
export const pendingGrantCode = (now = Date.now()) => pendingCode('grant', now)
export const forgetGrantCode = () => forgetCode('grant')

/** Where to go once signed in: back to the device or grant page when a code is waiting, else home. */
export const afterSignInPath = (): '/auth/device' | '/auth/grant' | '/' =>
  pendingDeviceCode() ? '/auth/device' : pendingGrantCode() ? '/auth/grant' : '/'

export const claimEnrollment = (userCode: string) =>
  answer(api.POST('/enrollments/claim', { body: { user_code: normalizeUserCode(userCode) } })).then((r) => r.enrollment)

export const approveEnrollment = (id: string, profile: string, label?: string) =>
  answer(
    api.POST('/enrollments/{id}/approve', { params: { path: { id } }, body: label ? { profile, label } : { profile } }),
  ).then((r) => r.enrollment)

export const denyEnrollment = (id: string) =>
  answer(api.POST('/enrollments/{id}/deny', { params: { path: { id } } })).then((r) => r.enrollment)

export const renameMachine = (id: string, label: string) =>
  answer(api.PATCH('/machines/{id}', { params: { path: { id } }, body: { label } })).then((r) => r.machine)

export const moveMachine = (id: string, profile: string) =>
  answer(api.PATCH('/machines/{id}', { params: { path: { id } }, body: { profile } })).then((r) => r.machine)

export const revokeMachine = (id: string, reason?: string) =>
  answer(api.POST('/machines/{id}/revoke', { params: { path: { id } }, body: reason ? { reason } : {} })).then(
    (r) => r.machine,
  )

// Machine grants (docs/04-api.md#machine-grants): `quiver import` asks for a short-lived token to upload to the
// library; the person approves it here with the code the terminal shows.
export type Grant = components['schemas']['GrantInfo']

export const findGrant = (userCode: string) =>
  answer(api.POST('/grants/find', { body: { user_code: normalizeUserCode(userCode) } })).then((r) => r.grant)

export const approveGrant = (userCode: string) =>
  answer(api.POST('/grants/approve', { body: { user_code: normalizeUserCode(userCode) } })).then((r) => r.grant)

export const denyGrant = (userCode: string) =>
  answer(api.POST('/grants/deny', { body: { user_code: normalizeUserCode(userCode) } })).then((r) => r.grant)
