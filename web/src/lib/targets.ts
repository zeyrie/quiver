// Agent targets, in the order the API and docs use (docs/06-agent-targets.md).

export const TARGETS = ['opencode', 'claude-code', 'codex', 'agents'] as const

export type Target = (typeof TARGETS)[number]

export function targetLabel(target: string): string {
  switch (target) {
    case 'opencode':
      return 'OpenCode'
    case 'claude-code':
      return 'Claude Code'
    case 'codex':
      return 'Codex'
    case 'agents':
      return '~/.agents'
    default:
      return target
  }
}

/** Where a target's rendered instructions file goes, for display. `agents` has none; its note explains why. */
export function instructionFile(target: string): string | null {
  switch (target) {
    case 'opencode':
      return "rendered/opencode.md in quiver's data directory"
    case 'claude-code':
      return '~/.claude/rules/quiver.md'
    case 'codex':
      return 'the quiver block in ~/.codex/AGENTS.md'
    default:
      return null
  }
}

export const agentsNote = 'no tool reads instructions there'

/** Keeps only known targets, in canonical order, dropping duplicates. */
export function canonicalTargets(targets: readonly string[]): Target[] {
  return TARGETS.filter((t) => targets.includes(t))
}
