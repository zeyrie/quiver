// Presentation only: how the CLI wraps quiver's block in ~/.codex/AGENTS.md when the file has no other text
// (internal/client/apply/block.go:SetBlock). Nothing here decides what the CLI writes.

export const CODEX_BEGIN = '<!-- quiver:begin -->'
export const CODEX_END = '<!-- quiver:end -->'
export const CODEX_LIMIT = 32 * 1024
export const CODEX_WARN = 28 * 1024

/** The managed block around content, ending with a newline; empty content leaves the markers on their own lines. */
export function codexBlock(content: string): string {
  const body = content === '' || content.endsWith('\n') ? content : `${content}\n`
  return `${CODEX_BEGIN}\n${body}${CODEX_END}\n`
}

/** `over` at or past the 32 KiB cap, `near` past the 28 KiB warning line. */
export function codexLevel(bytes: number): 'ok' | 'near' | 'over' {
  if (bytes >= CODEX_LIMIT) return 'over'
  if (bytes >= CODEX_WARN) return 'near'
  return 'ok'
}

// The CLI's check (targetkit.CheckCodexAgentsSize) also counts the user's own text in ~/.codex/AGENTS.md and
// project AGENTS.md files, so the real total can be larger than what the preview measures.
