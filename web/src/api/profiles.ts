import { queryOptions, type QueryClient } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

export type Profile = components['schemas']['ProfileResponse']
export type ProfileItem = components['schemas']['ProfileItemResponse']
export type ProfileItems = components['schemas']['ProfileItemsOutputBody']
export type ProfileItemInput = components['schemas']['ProfileItemInput']
export type Manifest = components['schemas']['Manifest']

export const profilesQuery = queryOptions({
  queryKey: ['profiles'],
  queryFn: async () => (await answer(api.GET('/profiles'))).profiles ?? [],
})

export function profileQuery(slug: string) {
  return queryOptions({
    queryKey: ['profile', slug],
    queryFn: () => answer(api.GET('/profiles/{slug}', { params: { path: { slug } } })).then((r) => r.profile),
  })
}

export function profileItemsQuery(slug: string) {
  return queryOptions({
    queryKey: ['profile-items', slug],
    queryFn: () => answer(api.GET('/profiles/{slug}/items', { params: { path: { slug } } })),
  })
}

export function manifestQuery(slug: string) {
  return queryOptions({
    queryKey: ['manifest', slug],
    queryFn: () => answer(api.GET('/profiles/{slug}/manifest', { params: { path: { slug } } })),
  })
}

export interface CreateProfileInput {
  slug: string
  name: string
  parent?: string
  targets?: string[]
}

export const createProfile = (input: CreateProfileInput) =>
  answer(
    api.POST('/profiles', {
      body: {
        slug: input.slug,
        name: input.name,
        parent: input.parent === undefined || input.parent === '' ? undefined : input.parent,
        targets: input.targets,
      },
    }),
  ).then((r) => r.profile)

export interface UpdateProfileInput {
  name?: string
  targets?: string[]
  /** A parent's slug, or '' to remove the parent. */
  parent?: string
}

/** Changes only the fields given. `parent: ''` removes the parent. */
export const updateProfile = (slug: string, input: UpdateProfileInput) => {
  const body: components['schemas']['UpdateProfileInputBody'] = {}
  if (input.name !== undefined) body.name = input.name
  if (input.targets !== undefined) body.targets = input.targets
  if (input.parent !== undefined) body.parent = input.parent
  return answer(api.PATCH('/profiles/{slug}', { params: { path: { slug } }, body })).then((r) => r.profile)
}

export async function deleteProfile(slug: string): Promise<void> {
  await answer(api.DELETE('/profiles/{slug}', { params: { path: { slug } } }))
}

/** Replaces all of a profile's items. `baseRevision` is the revision the draft was made from. */
export const replaceItems = (slug: string, baseRevision: number, items: ProfileItemInput[]) =>
  answer(api.PUT('/profiles/{slug}/items', { params: { path: { slug } }, body: { base_revision: baseRevision, items } }))

/**
 * One item of GET /profiles/{slug}/items as the PUT input. `pin` and `settings` are kept exactly as the server
 * sent them: a save never drops a pin or a setting the page didn't show. An unpinned item sends no `pin` key.
 */
export function toItemInput(item: ProfileItem): ProfileItemInput {
  const input: ProfileItemInput = {
    kind: item.kind,
    ref_id: item.ref_id,
    mode: item.mode,
    settings: item.settings ?? {},
  }
  if (item.pin) input.pin = item.pin
  return input
}

/** Everything that can change when a profile, its items or its targets change: the lists, the profile, items, renders and manifests. */
export function invalidateProfiles(queryClient: QueryClient) {
  for (const key of [['profiles'], ['profile'], ['profile-items'], ['render'], ['manifest']]) {
    void queryClient.invalidateQueries({ queryKey: key })
  }
}
