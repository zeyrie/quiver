import { queryOptions, type QueryClient } from '@tanstack/react-query'

import { answer, api } from './client'
import type { components } from './schema'

export type Instruction = components['schemas']['InstructionResponse']
export type InstructionVersion = components['schemas']['InstructionVersionResponse']
export type InstructionDetail = components['schemas']['GetInstructionOutputBody']
export type RenderedInstructions = components['schemas']['RenderInstructionsOutputBody']

export const instructionsKey = ['instructions'] as const

export function instructionsQuery(includeArchived = false) {
  return queryOptions({
    queryKey: [...instructionsKey, { includeArchived }],
    queryFn: async () =>
      (await answer(api.GET('/instructions', { params: { query: { include_archived: includeArchived } } })))
        .instructions ?? [],
  })
}

export function instructionQuery(slug: string) {
  return queryOptions({
    queryKey: ['instruction', slug],
    queryFn: () => answer(api.GET('/instructions/{slug}', { params: { path: { slug } } })),
  })
}

export function instructionVersionsQuery(slug: string) {
  return queryOptions({
    queryKey: ['instruction', slug, 'versions'],
    queryFn: async () =>
      (await answer(api.GET('/instructions/{slug}/versions', { params: { path: { slug } } }))).versions ?? [],
  })
}

export interface CreateInstructionInput {
  slug: string
  title: string
  targets: string[] | null
  position: number
  body: string
  message?: string
}

export const createInstruction = (input: CreateInstructionInput) =>
  answer(
    api.POST('/instructions', {
      body: {
        slug: input.slug,
        title: input.title,
        targets: input.targets && input.targets.length > 0 ? input.targets : undefined,
        position: input.position,
        body: input.body,
        message: input.message === '' ? undefined : input.message,
      },
    }),
  )

export interface UpdateInstructionInput {
  title?: string
  targets?: string[]
  position?: number
}

export const updateInstruction = (slug: string, input: UpdateInstructionInput) =>
  answer(
    api.PATCH('/instructions/{slug}', {
      params: { path: { slug } },
      body: input,
    }),
  ).then((r) => r.instruction)

/**
 * Puts the active (non-archived) fragments in this order with one request: `slugs` must name every one of them
 * exactly once. The server answers 409 stale_order when the list changed since it was read.
 */
export const reorderInstructions = (slugs: string[]) =>
  answer(api.PUT('/instructions/order', { body: { slugs } })).then((r) => r.instructions ?? [])

export interface SaveVersionInput {
  body: string
  message: string
  baseVersion: number
}

/** Saves a new version of the fragment. The body is sent exactly as given. */
export const saveInstructionVersion = (slug: string, input: SaveVersionInput) =>
  answer(
    api.POST('/instructions/{slug}/versions', {
      params: { path: { slug } },
      body: {
        body: input.body,
        message: input.message === '' ? undefined : input.message,
        base_version: input.baseVersion,
      },
    }),
  ).then((r) => r.version)

export const archiveInstruction = (slug: string) =>
  answer(api.DELETE('/instructions/{slug}', { params: { path: { slug } } })).then((r) => r.instruction)

export const unarchiveInstruction = (slug: string) =>
  answer(api.POST('/instructions/{slug}/unarchive', { params: { path: { slug } } })).then((r) => r.instruction)

/** The rendered instructions file of a profile for one target, as the CLI would write it. */
export function renderQuery(profileSlug: string, target: string) {
  return queryOptions({
    queryKey: ['render', profileSlug, target],
    queryFn: () =>
      answer(
        api.GET('/profiles/{slug}/instructions/{target}', {
          params: { path: { slug: profileSlug, target } },
        }),
      ),
  })
}

/**
 * Everything that can change when a fragment changes: the lists, the fragment itself, profiles (their revisions
 * bump), renders and manifests. Call after every instruction mutation. Resolves when the active ones have been
 * refetched (a failed refetch shows on its query, it doesn't reject this).
 */
export async function invalidateLibrary(queryClient: QueryClient): Promise<void> {
  const keys = [['instructions'], ['instruction'], ['profiles'], ['profile'], ['profile-items'], ['render'], ['manifest']]
  await Promise.all(keys.map((key) => queryClient.invalidateQueries({ queryKey: key })))
}
