import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

// Part C of QVR-12 adds the rest of the profiles module (profilesQuery, profileQuery, manifestQuery, mutations)
// and moves profilesQuery here from machines.ts. Part A needs only a profile's items, for the instruction preview.

export type ProfileItem = components['schemas']['ProfileItemResponse']
export type ProfileItems = components['schemas']['ProfileItemsOutputBody']

export function profileItemsQuery(slug: string) {
  return queryOptions({
    queryKey: ['profile-items', slug],
    queryFn: () => answer(api.GET('/profiles/{slug}/items', { params: { path: { slug } } })),
  })
}
