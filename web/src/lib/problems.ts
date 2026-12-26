// Friendly one-line hints for the API's problem codes, always shown next to the server's own detail. The server
// stays the authority: these only add a readable summary for the codes the console meets most.

const hints: Record<string, string> = {
  missing_skill_md: 'A skill needs SKILL.md at its root.',
  unsafe_path: "A file path isn't allowed.",
  file_too_large: 'A file is over 5 MB.',
  skill_too_large: 'The skill is over 50 MB.',
  too_many_files: 'More than 1000 files.',
  duplicate_path: 'Two paths clash.',
  path_conflict: 'Two paths clash.',
  invalid_mode: 'A file mode must be 0644 or 0755.',
  quota_exceeded: 'This would take you over your storage quota.',
  slug_taken: 'That slug is already used.',
  skill_archived: 'This skill is archived. Restore it first.',
  stale_version: 'Someone else saved a newer version while you were working.',
  invalid: 'The server didn’t accept this.',
  has_children: 'Other profiles inherit from this one.',
  profile_in_use: 'Machines are still on this profile.',
}

/** A short readable line for a problem code, or null when there is no specific hint. */
export function problemHint(code: string | undefined): string | null {
  if (!code) return null
  return hints[code] ?? null
}

/** The API code of an error, if it has one. */
export function errorCode(err: unknown): string | undefined {
  if (typeof err !== 'object' || err === null) return undefined
  const code = (err as { code?: unknown }).code
  return typeof code === 'string' ? code : undefined
}
