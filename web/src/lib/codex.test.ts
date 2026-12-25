/// <reference types="node" />
import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

import { codexBlock, codexLevel } from './codex'

// The CLI's golden output for a fresh ~/.codex/AGENTS.md (internal/client/targets/codex/testdata/fresh-AGENTS.md):
// begin marker, the rendered content's header line, a blank line, the bodies, the end marker.
const fixture = readFileSync(
  path.resolve(import.meta.dirname, '../../../internal/client/targets/codex/testdata/fresh-AGENTS.md'),
  'utf8',
)
const lines = fixture.split('\n')
// Strip the begin marker (first line) and the end marker (the last non-empty line, with the trailing newline).
const content = lines.slice(1, lines.lastIndexOf('<!-- quiver:end -->')).join('\n') + '\n'

describe('codexBlock', () => {
  it('wraps rendered content exactly as the CLI writes a fresh AGENTS.md', () => {
    expect(content.startsWith('<!-- Managed by quiver (profile: personal, revision 2)')).toBe(true)
    expect(codexBlock(content)).toBe(fixture)
  })

  it('leaves empty content with the markers on their own lines', () => {
    expect(codexBlock('')).toBe('<!-- quiver:begin -->\n<!-- quiver:end -->\n')
  })

  it('adds a missing final newline once', () => {
    expect(codexBlock('a')).toBe('<!-- quiver:begin -->\na\n<!-- quiver:end -->\n')
    expect(codexBlock('a\n')).toBe('<!-- quiver:begin -->\na\n<!-- quiver:end -->\n')
  })
})

describe('codexLevel', () => {
  it('warns at 28 KiB and is over at 32 KiB', () => {
    expect(codexLevel(28671)).toBe('ok')
    expect(codexLevel(28672)).toBe('near')
    expect(codexLevel(32767)).toBe('near')
    expect(codexLevel(32768)).toBe('over')
  })
})
