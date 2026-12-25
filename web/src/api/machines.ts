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
