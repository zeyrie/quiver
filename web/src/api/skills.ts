import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

// Part B of QVR-12 adds the rest of the skills module (types, queries, mutations). Part A needs the list for the
// home page count and the command palette; Part B extends this file.

export type Skill = components['schemas']['SkillResponse']

export function skillsQuery(includeArchived = false) {
  return queryOptions({
    queryKey: ['skills', { includeArchived }],
    queryFn: async () =>
      (await answer(api.GET('/skills', { params: { query: { include_archived: includeArchived } } }))).skills ?? [],
  })
}
