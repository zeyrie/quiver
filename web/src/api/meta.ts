import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

export type Meta = components['schemas']['Meta']

export const metaQuery = queryOptions({
  queryKey: ['meta'],
  queryFn: () => answer(api.GET('/meta')),
  staleTime: Infinity,
})

/** How the console shows the server's build, e.g. "0.1.0 (808c652)". */
export function versionLabel(meta: Meta): string {
  return meta.commit && meta.commit !== 'none' ? `${meta.version} (${meta.commit})` : meta.version
}
