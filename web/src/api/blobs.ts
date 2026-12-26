import { queryOptions } from '@tanstack/react-query'

import { answer, api } from './client'

const HEX64 = /^[0-9a-f]{64}$/

/** The 64 lower-case hex characters of a content hash, `sha256:<hex>` or bare hex. Throws on anything else. */
export function hexOf(prefixed: string): string {
  const hex = prefixed.startsWith('sha256:') ? prefixed.slice('sha256:'.length) : prefixed
  if (!HEX64.test(hex)) throw new Error(`not a sha256 hash: ${prefixed}`)
  return hex
}

/** The exact bytes of a blob, by its content hash (`sha256:<hex>` or bare hex). */
export async function fetchBlob(sha256: string): Promise<Uint8Array> {
  const data = await answer(
    api.GET('/blobs/{sha256}', { params: { path: { sha256: hexOf(sha256) } }, parseAs: 'arrayBuffer' }),
  )
  return new Uint8Array(data)
}

/** Blobs are immutable (their name is their hash), so they are cached forever. */
export function blobQuery(sha256: string) {
  return queryOptions({
    queryKey: ['blob', hexOf(sha256)],
    queryFn: () => fetchBlob(sha256),
    staleTime: Infinity,
  })
}
