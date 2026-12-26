// Names for the body hashes of a profile's manifest. The manifest lists instruction fragments per target as
// body hashes, in render order (docs/04-api.md#profiles); this maps each hash back to the fragment it came from,
// so the Manifest tab shows names. A hash that matches no known fragment version is reported as unknown rather
// than hidden.

import type { Instruction, InstructionVersion } from '@/api/instructions'

export interface ManifestFragmentRow {
  /** The body hash as the manifest lists it, `sha256:<hex>`. */
  hash: string
  /** The fragment's slug, title and the version whose body has this hash; absent when unknown. */
  slug?: string
  title?: string
  version?: number
  /** True when no known current version or listed version has this body hash. */
  unknown: boolean
}

type FragmentLike = Pick<Instruction, 'slug' | 'title' | 'current_version' | 'body_sha256'>
type VersionLike = Pick<InstructionVersion, 'version' | 'body_sha256'>

/**
 * The fragments behind a target's body hashes, in manifest order. `fragments` are the current fragments (from
 * GET /instructions?include_archived=true, so archived ones are named too); `versionsBySlug` holds all versions
 * of the fragments whose older versions may appear (the pinned ones). A match is exact: `hash` equals a
 * version's `body_sha256`. Each row keeps its place; an unmatched hash is an `unknown` row.
 */
export function fragmentNames(
  hashes: readonly string[],
  fragments: readonly FragmentLike[],
  versionsBySlug: Readonly<Record<string, readonly VersionLike[]>>,
): ManifestFragmentRow[] {
  // Every known version's hash, exact: current versions first, then the listed older versions.
  const byHash = new Map<string, { slug: string; title: string; version: number }>()
  for (const f of fragments) {
    byHash.set(f.body_sha256, { slug: f.slug, title: f.title, version: f.current_version })
  }
  for (const f of fragments) {
    const versions = versionsBySlug[f.slug]
    if (!versions) continue
    for (const v of versions) {
      if (!byHash.has(v.body_sha256)) byHash.set(v.body_sha256, { slug: f.slug, title: f.title, version: v.version })
    }
  }
  return hashes.map((hash) => {
    const hit = byHash.get(hash)
    if (!hit) return { hash, unknown: true }
    return { hash, ...hit, unknown: false }
  })
}

/** The short hash shown for an unknown fragment: the first 12 hex digits of the digest. */
export function shortHash(hash: string): string {
  const hex = hash.startsWith('sha256:') ? hash.slice('sha256:'.length) : hash
  return hex.slice(0, 12)
}
