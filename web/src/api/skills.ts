import { queryOptions, type QueryClient } from '@tanstack/react-query'

import { toBase64 } from '@/lib/bytes'

import { answer, api } from './client'
import type { components } from './schema'

export type Skill = components['schemas']['SkillResponse']
export type SkillVersion = components['schemas']['SkillVersionResponse']
export type Warning = components['schemas']['WarningResponse']

export const skillsKey = ['skills'] as const

export function skillsQuery(includeArchived = false) {
  return queryOptions({
    queryKey: [...skillsKey, { includeArchived }],
    queryFn: async () =>
      (await answer(api.GET('/skills', { params: { query: { include_archived: includeArchived } } }))).skills ?? [],
  })
}

/** A skill with its current version, in one answer. */
export function skillQuery(slug: string) {
  return queryOptions({
    queryKey: ['skill', slug],
    queryFn: () => answer(api.GET('/skills/{slug}', { params: { path: { slug } } })),
  })
}

export function skillVersionsQuery(slug: string) {
  return queryOptions({
    queryKey: ['skill', slug, 'versions'],
    queryFn: async () =>
      (await answer(api.GET('/skills/{slug}/versions', { params: { path: { slug } } }))).versions ?? [],
  })
}

export interface SkillFile {
  path: string
  content_base64: string
  mode: '0644' | '0755'
}

export interface CreateSkillResult {
  skill: Skill
  version: SkillVersion
  warnings: Warning[]
}

export interface PushSkillInput {
  files: SkillFile[]
  message: string
  baseVersion: number
}

/** Creates a skill from files. Each file is sent as given: the content isn't touched. */
export async function createSkillFromFiles(input: {
  slug: string
  files: SkillFile[]
  message?: string
}): Promise<CreateSkillResult> {
  const res = await answer(
    api.POST('/skills', {
      body: {
        slug: input.slug,
        files: input.files,
        message: input.message === '' ? undefined : input.message,
      },
    }),
  )
  return { skill: res.skill, version: res.version, warnings: res.warnings ?? [] }
}

/** Creates a skill from a tar.gz archive, base64-encoded in JSON. */
export async function createSkillFromTarGz(input: {
  slug: string
  tarGz: Uint8Array
  message?: string
}): Promise<CreateSkillResult> {
  const res = await answer(
    api.POST('/skills', {
      body: {
        slug: input.slug,
        tar_gz_base64: toBase64(input.tarGz),
        message: input.message === '' ? undefined : input.message,
      },
    }),
  )
  return { skill: res.skill, version: res.version, warnings: res.warnings ?? [] }
}

/** Pushes a new version of a skill. `baseVersion` is the current version the draft was made from. */
export async function pushSkillVersion(
  slug: string,
  input: PushSkillInput,
): Promise<{ version: SkillVersion; warnings: Warning[] }> {
  const res = await answer(
    api.POST('/skills/{slug}/versions', {
      params: { path: { slug } },
      body: {
        files: input.files,
        message: input.message === '' ? undefined : input.message,
        base_version: input.baseVersion,
      },
    }),
  )
  return { version: res.version, warnings: res.warnings ?? [] }
}

export const restoreSkillVersion = (slug: string, version: number, message?: string) =>
  answer(
    api.POST('/skills/{slug}/versions/{version}/restore', {
      params: { path: { slug, version } },
      body: message ? { message } : {},
    }),
  ).then((r) => r.version)

export const archiveSkill = (slug: string) =>
  answer(api.DELETE('/skills/{slug}', { params: { path: { slug } } })).then((r) => r.skill)

export const unarchiveSkill = (slug: string) =>
  answer(api.POST('/skills/{slug}/unarchive', { params: { path: { slug } } })).then((r) => r.skill)

export const updateSkillDescription = (slug: string, description: string) =>
  answer(api.PATCH('/skills/{slug}', { params: { path: { slug } }, body: { description } })).then((r) => r.skill)

/** Everything that can change when a skill changes: its list and detail, profiles (revisions bump) and manifests. */
export function invalidateSkills(queryClient: QueryClient) {
  for (const key of [['skills'], ['skill'], ['profiles'], ['profile'], ['profile-items'], ['manifest']]) {
    void queryClient.invalidateQueries({ queryKey: key })
  }
}
