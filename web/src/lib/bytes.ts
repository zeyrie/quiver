// Byte-exact helpers for text the console edits and saves (instruction bodies, skill files). Nothing here trims,
// normalises newlines or strips a BOM: what the user typed is what is sent.

/** The UTF-8 length of a string, in bytes. */
export function utf8Size(s: string): number {
  return new TextEncoder().encode(s).length
}

/** Bytes with binary units: `512 B`, `1.5 KiB`, `2.0 MiB`. */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let value = n / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit++
  }
  return `${value.toFixed(1)} ${units[unit]}`
}

/** Base64 of bytes, built in chunks so large input doesn't overflow the call stack. */
export function toBase64(u8: Uint8Array): string {
  let binary = ''
  const chunk = 32 * 1024
  for (let i = 0; i < u8.length; i += chunk) {
    binary += String.fromCharCode(...u8.subarray(i, i + chunk))
  }
  return btoa(binary)
}

export function fromBase64(s: string): Uint8Array {
  const binary = atob(s)
  const out = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i)
  return out
}

/**
 * The text of bytes, or null when it isn't UTF-8 text (a NUL in the first 8,000 bytes, or invalid UTF-8). A BOM is
 * kept (`ignoreBOM`), so re-encoding gives the same bytes back.
 */
export function decodeText(u8: Uint8Array): string | null {
  const head = u8.subarray(0, 8000)
  if (head.includes(0)) return null
  try {
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(u8)
  } catch {
    return null
  }
}

export function encodeText(s: string): Uint8Array {
  return new TextEncoder().encode(s)
}
