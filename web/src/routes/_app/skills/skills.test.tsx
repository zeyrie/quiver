import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { bytes, json, mockApi, problem } from '@/test/fetch'
import { editorView, queryEditor, typeInto } from '@/test/editor'
import { beforeUnloadBlocked, renderApp } from '@/test/render'
import { fromBase64 } from '@/lib/bytes'

afterEach(() => vi.unstubAllGlobals())

const HEX = (c: string) => c.repeat(64)
const toBytes = (s: string) => new TextEncoder().encode(s)
const fromText = (b64: string) => new TextDecoder().decode(fromBase64(b64))

function skill(o: Record<string, unknown> = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000s1',
    slug: 'example-skill',
    origin: 'own',
    description: 'Does a thing',
    current_version: 2,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

function version(o: Record<string, unknown> = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000v2',
    version: 2,
    tree_sha256: `sha256:${HEX('7')}`,
    frontmatter: { name: 'example-skill', description: 'Does a thing' },
    message: '',
    created_from: 'console',
    created_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

function profile(o: Record<string, unknown> = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000p1',
    slug: 'personal',
    name: 'Personal',
    parent: null,
    targets: null,
    revision: 1,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

/** A tree and blobs by hex, for the mock API: blobHex('hex'). */
const blobMap: Record<string, Uint8Array> = {}
function blobBytes(hex: string): Uint8Array {
  return blobMap[hex] ?? toBytes('')
}

interface TreeFile {
  path: string
  text?: string
  raw?: Uint8Array
  mode?: '0644' | '0755'
  blob?: string
}

/** Builds a tree JSON blob and registers each file's blob under its hex id (a letter-repeated 64 hex). */
function tree(files: TreeFile[], treeHex = '7') {
  const entries = files.map((f, i) => {
    const blob = f.blob ?? HEX((i + 10).toString(16))
    if (f.raw) blobMap[blob] = f.raw
    else blobMap[blob] = toBytes(f.text ?? '')
    return { path: f.path, mode: f.mode ?? '0644', blob }
  })
  blobMap[HEX(treeHex)] = toBytes(JSON.stringify(entries))
  return { entries, treeSha: `sha256:${HEX(treeHex)}` }
}

function skillApiRoutes(o: {
  skill?: Record<string, unknown>
  version?: Record<string, unknown>
  files: TreeFile[]
  treeHex?: string
  extra?: Record<string, (req: any) => Response | Promise<Response>>
}) {
  const t = tree(o.files, o.treeHex ?? '7')
  const routes: Record<string, any> = {
    'GET /api/v1/skills/:slug': () =>
      json({ skill: skill(o.skill), current: version({ ...o.version, tree_sha256: t.treeSha }) }),
    'GET /api/v1/skills/:slug/versions': () =>
      json({ versions: [version({ ...o.version, tree_sha256: t.treeSha })] }),
    'GET /api/v1/blobs/:sha256': ({ params }: Record<string, any>) => bytes(blobBytes(params.sha256)),
    ...(o.extra ?? {}),
  }
  return { routes, t }
}

describe('skills list', () => {
  it('lists rows with description and profile badges, one profile including the skill', async () => {
    mockApi({
      'GET /api/v1/skills': () =>
        json({ skills: [skill({ slug: 'example-skill', description: 'Does a thing', current_version: 2 })] }),
      'GET /api/v1/profiles': () =>
        json({
          profiles: [
            profile({ slug: 'personal', name: 'Personal' }),
            profile({ slug: 'work', name: 'Work' }),
          ],
        }),
      'GET /api/v1/profiles/personal/items': () =>
        json({
          revision: 1,
          items: [{ kind: 'skill', ref_slug: 'example-skill', ref_label: 'example-skill', mode: 'include' }],
        }),
      'GET /api/v1/profiles/work/items': () => json({ revision: 1, items: [] }),
    })
    renderApp('/skills')
    const link = await screen.findByRole('link', { name: 'example-skill' })
    const row = link.closest('tr')!
    expect(within(row).getByText('Does a thing')).toBeTruthy()
    expect(within(row).getByText('v2')).toBeTruthy()
    expect(within(row).getByText('Personal')).toBeTruthy()
    expect(within(row).queryByText('Work')).toBeNull()
  })
})

describe('skill detail', () => {
  it('a clean page does not cancel beforeunload; an edited file does', async () => {
    const { routes } = skillApiRoutes({ files: [{ path: 'SKILL.md', text: '# Example\n', blob: HEX('a') }] })
    mockApi(routes)
    const { container } = renderApp('/skills/example-skill', { history: 'browser' })
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    expect(beforeUnloadBlocked()).toBe(false)
    typeInto(editorView(container), 'more')
    await waitFor(() => expect(beforeUnloadBlocked()).toBe(true))
  })

  it('opens SKILL.md in the editor and shows a binary file as binary with no editor', async () => {
    const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d])
    const { routes } = skillApiRoutes({
      files: [
        { path: 'SKILL.md', text: '---\nname: example-skill\n---\n# Example\n', blob: HEX('a') },
        { path: 'logo.png', raw: png, blob: HEX('b') },
      ],
    })
    mockApi(routes)
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    expect(editorView(container).state.sliceDoc()).toBe('---\nname: example-skill\n---\n# Example\n')

    await user.click(screen.getByRole('button', { name: /logo\.png/ }))
    expect(await screen.findByText(/Binary file · 12 B · image · not editable here/)).toBeTruthy()
    expect(queryEditor(container, '.cm-editor')).toBeNull()
  })

  it('toggling the executable bit and saving sends that file 0755, SKILL.md as its original bytes and base_version = current', async () => {
    const originalSkillMd = new Uint8Array([0xef, 0xbb, 0xbf, ...toBytes('---\r\nname: example-skill\r\n---\r\n')])
    const sent: any[] = []
    const { routes } = skillApiRoutes({
      files: [
        { path: 'SKILL.md', raw: originalSkillMd, blob: HEX('a') },
        { path: 'scripts/run.sh', text: '#!/bin/sh\necho hi\n', mode: '0644', blob: HEX('c') },
      ],
      extra: {
        'POST /api/v1/skills/:slug/versions': ({ json: read }: { json: () => any }) => {
          sent.push(read())
          return json({ version: version({ version: 3 }) }, 201)
        },
      },
    })
    mockApi(routes)
    const { user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(screen.getByRole('button', { name: /run\.sh/ })).toBeTruthy())
    await user.click(screen.getByRole('button', { name: /run\.sh/ }))
    await waitFor(() => expect(screen.getByLabelText('Executable (0755)')).toBeTruthy())
    await user.click(screen.getByLabelText('Executable (0755)'))
    await user.click(screen.getByRole('button', { name: 'Save new version' }))

    await waitFor(() => expect(sent.length).toBe(1))
    expect(sent[0].base_version).toBe(2)
    const files = Object.fromEntries(sent[0].files.map((f: any) => [f.path, f]))
    expect(files['scripts/run.sh'].mode).toBe('0755')
    expect(files['SKILL.md'].content_base64).toBe(btoa(String.fromCharCode(...originalSkillMd)))
    expect(sent[0].files).toHaveLength(2)
  })

  it('an edit of notes.md is sent byte-exactly: x CRLF plus y', async () => {
    const sent: any[] = []
    const { routes } = skillApiRoutes({
      files: [
        { path: 'SKILL.md', text: 'skill', blob: HEX('a') },
        { path: 'notes.md', text: 'x\r\n', blob: HEX('c') },
      ],
      extra: {
        'POST /api/v1/skills/:slug/versions': ({ json: read }: { json: () => any }) => {
          sent.push(read())
          return json({ version: version({ version: 3 }) }, 201)
        },
      },
    })
    mockApi(routes)
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await user.click(screen.getByRole('button', { name: /notes\.md/ }))
    await waitFor(() => expect(screen.getByRole('button', { name: /notes\.md/ }).getAttribute('aria-current')).toBe('true'))
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    await waitFor(() => expect(editorView(container).state.sliceDoc()).toBe('x\r\n'))
    typeInto(editorView(container), 'y')
    await user.click(screen.getByRole('button', { name: 'Save new version' }))
    await waitFor(() => expect(sent.length).toBe(1))
    const notes = sent[0].files.find((f: any) => f.path === 'notes.md')
    expect(fromText(notes.content_base64)).toBe('x\r\ny')
  })

  it('a 409 stale_version shows the conflict panel and keeps the draft', async () => {
    let posts = 0
    const { routes } = skillApiRoutes({
      files: [
        { path: 'SKILL.md', text: 'mine', blob: HEX('a') },
        { path: 'other.txt', text: 'theirs', blob: HEX('d') },
      ],
      extra: {
        'POST /api/v1/skills/:slug/versions': () => {
          posts++
          if (posts === 1) return problem(409, 'stale_version', 'base_version 2 is stale; the current version is 3')
          return json({ version: version({ version: 4 }) }, 201)
        },
      },
    })
    mockApi(routes)
    // When the save is refused, the refetch returns version 3 with a changed file.
    let gets = 0
    const fresh = tree([
      { path: 'SKILL.md', text: 'mine', blob: HEX('a') },
      { path: 'other.txt', text: 'changed by them', blob: HEX('e') },
    ], '9')
    const mock = mockApi({
      ...routes,
      'GET /api/v1/skills/:slug': () => {
        gets++
        if (gets === 1) return routes['GET /api/v1/skills/:slug'](null)
        return json({ skill: skill({ current_version: 3 }), current: version({ version: 3, tree_sha256: fresh.treeSha }) })
      },
    })
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    typeInto(editorView(container), ', edited')
    await user.click(screen.getByRole('button', { name: 'Save new version' }))

    const alert = await screen.findByText(/Someone else saved version 3 of this skill/)
    expect(alert.textContent).toContain('Your draft is still here.')
    // The draft is untouched.
    expect(queryEditor(container, '.cm-editor')!.textContent).toContain('mine, edited')
    await user.click(screen.getByRole('button', { name: 'Save mine on top' }))
    await waitFor(() => expect(mock.calls.filter((c) => c.method === 'POST').length).toBe(2))
    const second = JSON.parse(mock.calls.filter((c) => c.method === 'POST')[1].text)
    expect(second.base_version).toBe(3)
  })

  it('a 422 unsafe_path shows problemHint plus the detail', async () => {
    const { routes } = skillApiRoutes({
      files: [{ path: 'SKILL.md', text: 'x', blob: HEX('a') }],
      extra: {
        'POST /api/v1/skills/:slug/versions': () => problem(422, 'unsafe_path', 'path "../etc/passwd" is not allowed'),
      },
    })
    mockApi(routes)
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    typeInto(editorView(container), 'y')
    await user.click(screen.getByRole('button', { name: 'Save new version' }))
    expect(await screen.findByText("A file path isn't allowed.")).toBeTruthy()
    expect(screen.getByText(/path "\.\.\/etc\/passwd" is not allowed/)).toBeTruthy()
  })

  it('lists the warnings in a save response', async () => {
    const { routes } = skillApiRoutes({
      files: [{ path: 'SKILL.md', text: 'x', blob: HEX('a') }],
      extra: {
        'POST /api/v1/skills/:slug/versions': () =>
          json(
            {
              version: version({ version: 3 }),
              warnings: [{ code: 'missing_description', message: 'SKILL.md has no description; it won’t be advertised.' }],
            },
            201,
          ),
      },
    })
    mockApi(routes)
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    typeInto(editorView(container), 'y')
    await user.click(screen.getByRole('button', { name: 'Save new version' }))
    expect(await screen.findByText(/SKILL\.md has no description/)).toBeTruthy()
  })
})

describe('new skill', () => {
  it('creates from a .tar.gz File, sending tar_gz_base64 and taking the slug from the filename', async () => {
    const archiveBytes = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 0x01, 0x02])
    const expectedB64 = btoa(String.fromCharCode(...archiveBytes))
    const sent: any[] = []
    mockApi({
      'POST /api/v1/skills': ({ json: read }: { json: () => any }) => {
        sent.push(read())
        return json({ skill: skill({ slug: 'my-skill' }), version: version({ version: 1 }), warnings: [] }, 201)
      },
      'GET /api/v1/skills/:slug': () =>
        json({ skill: skill({ slug: 'my-skill' }), current: version({ version: 1, tree_sha256: `sha256:${HEX('7')}` }) }),
      'GET /api/v1/skills/:slug/versions': () => json({ versions: [version({ version: 1 })] }),
      'GET /api/v1/blobs/:sha256': () => bytes(toBytes('[]')),
    })
    const { user } = renderApp('/skills/new')
    await screen.findByRole('heading', { name: 'New skill' })
    await user.click(screen.getByRole('tab', { name: /Upload a \.tar\.gz/ }))
    const archive = new File([archiveBytes], 'My Skill.tar.gz', { type: 'application/gzip' })
    await user.upload(screen.getByLabelText('Archive'), archive)
    expect((screen.getByLabelText('Slug') as HTMLInputElement).value).toBe('my-skill')
    await user.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(sent.length).toBe(1))
    expect(sent[0].tar_gz_base64).toBe(expectedB64)
    expect(sent[0].slug).toBe('my-skill')
    // It navigates to the new skill.
    await screen.findByRole('heading', { name: /my-skill/ })
  })

  it('creates from a folder: JSON files hold the stripped paths, without .DS_Store', async () => {
    const sent: any[] = []
    mockApi({
      'POST /api/v1/skills': ({ json: read }: { json: () => any }) => {
        sent.push(read())
        return json({ skill: skill({ slug: 'my-skill' }), version: version({ version: 1 }), warnings: [] }, 201)
      },
      'GET /api/v1/skills/:slug': () =>
        json({ skill: skill({ slug: 'my-skill' }), current: version({ version: 1, tree_sha256: `sha256:${HEX('7')}` }) }),
      'GET /api/v1/skills/:slug/versions': () => json({ versions: [version({ version: 1 })] }),
      'GET /api/v1/blobs/:sha256': () => bytes(toBytes('[]')),
    })
    const { user } = renderApp('/skills/new')
    await screen.findByRole('heading', { name: 'New skill' })
    await user.click(screen.getByRole('tab', { name: 'Upload a folder' }))
    const make = (relative: string, content: string) => {
      const f = new File([content], relative.split('/').pop()!, { type: 'text/plain' })
      Object.defineProperty(f, 'webkitRelativePath', { value: relative })
      return f
    }
    await user.upload(screen.getByLabelText('Folder'), [
      make('my-skill/SKILL.md', 'the skill'),
      make('my-skill/.DS_Store', 'junk'),
    ])
    await waitFor(() => expect(screen.getByLabelText('Include SKILL.md')).toBeTruthy())
    await user.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(sent.length).toBe(1))
    expect(sent[0].files.map((f: any) => f.path)).toEqual(['SKILL.md'])
    expect(fromText(sent[0].files[0].content_base64)).toBe('the skill')
  })

  it('reads an ignored file only once it is included, at Create, and sends it', async () => {
    const sent: any[] = []
    mockApi({
      'POST /api/v1/skills': ({ json: read }: { json: () => any }) => {
        sent.push(read())
        return json({ skill: skill({ slug: 'my-skill' }), version: version({ version: 1 }), warnings: [] }, 201)
      },
      'GET /api/v1/skills/:slug': () =>
        json({ skill: skill({ slug: 'my-skill' }), current: version({ version: 1, tree_sha256: `sha256:${HEX('7')}` }) }),
      'GET /api/v1/skills/:slug/versions': () => json({ versions: [version({ version: 1 })] }),
      'GET /api/v1/blobs/:sha256': () => bytes(toBytes('[]')),
    })
    const { user } = renderApp('/skills/new')
    await screen.findByRole('heading', { name: 'New skill' })
    await user.click(screen.getByRole('tab', { name: 'Upload a folder' }))
    // Files that count how often they are read.
    const reads: Record<string, number> = {}
    const make = (relative: string, content: string) => {
      const f = new File([content], relative.split('/').pop()!, { type: 'text/plain' })
      Object.defineProperty(f, 'webkitRelativePath', { value: relative })
      const read = f.arrayBuffer.bind(f)
      f.arrayBuffer = () => {
        reads[relative] = (reads[relative] ?? 0) + 1
        return read()
      }
      return f
    }
    await user.upload(screen.getByLabelText('Folder'), [
      make('my-skill/SKILL.md', 'the skill'),
      make('my-skill/.DS_Store', 'junk'),
      make('my-skill/__MACOSX/._SKILL.md', 'mac'),
    ])
    await waitFor(() => expect(screen.getByLabelText('Include SKILL.md')).toBeTruthy())
    // Listed unchecked with their sizes, but not read.
    const checked = (path: string) => screen.getByRole('checkbox', { name: `Include ${path}` }).getAttribute('aria-checked')
    expect(checked('.DS_Store')).toBe('false')
    expect(checked('__MACOSX/._SKILL.md')).toBe('false')
    const row = (path: string) => screen.getByText(path, { selector: 'td' }).closest('tr')!
    expect(within(row('.DS_Store')).getByText('4 B')).toBeTruthy()
    expect(within(row('__MACOSX/._SKILL.md')).getByText('3 B')).toBeTruthy()
    expect(reads).toEqual({ 'my-skill/SKILL.md': 1 })

    // Include .DS_Store: it is read when the skill is created, and sent; __MACOSX/ is still never read.
    await user.click(screen.getByRole('checkbox', { name: 'Include .DS_Store' }))
    expect(reads).toEqual({ 'my-skill/SKILL.md': 1 })
    await user.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(sent.length).toBe(1))
    expect(sent[0].files.map((f: any) => f.path)).toEqual(['.DS_Store', 'SKILL.md'])
    expect(sent[0].files.map((f: any) => fromText(f.content_base64))).toEqual(['junk', 'the skill'])
    expect(reads).toEqual({ 'my-skill/SKILL.md': 1, 'my-skill/.DS_Store': 1 })
  })

  it('an included ignored file that breaks the limits, or cannot be read, stops Create with a message', async () => {
    const posts: unknown[] = []
    mockApi({
      'POST /api/v1/skills': ({ json: read }: { json: () => any }) => {
        posts.push(read())
        return json({ skill: skill({ slug: 'my-skill' }), version: version({ version: 1 }), warnings: [] }, 201)
      },
    })
    const reads: Record<string, number> = {}
    const make = (relative: string, content: string, opts: { size?: number; fails?: boolean } = {}) => {
      const f = new File([content], relative.split('/').pop()!, { type: 'text/plain' })
      Object.defineProperty(f, 'webkitRelativePath', { value: relative })
      if (opts.size !== undefined) Object.defineProperty(f, 'size', { value: opts.size })
      const read = f.arrayBuffer.bind(f)
      f.arrayBuffer = () => {
        reads[relative] = (reads[relative] ?? 0) + 1
        return opts.fails ? Promise.reject(new DOMException('The file changed.', 'NotReadableError')) : read()
      }
      return f
    }
    const chooseAndCreate = async (files: File[]) => {
      const { user, unmount } = renderApp('/skills/new')
      await screen.findByRole('heading', { name: 'New skill' })
      await user.click(screen.getByRole('tab', { name: 'Upload a folder' }))
      await user.upload(screen.getByLabelText('Folder'), files)
      await user.click(await screen.findByRole('checkbox', { name: 'Include .DS_Store' }))
      await user.click(screen.getByRole('button', { name: 'Create' }))
      return unmount
    }

    // An oversized .DS_Store, ticked: the limit message, and it is never read.
    let unmount = await chooseAndCreate([
      make('my-skill/SKILL.md', 'the skill'),
      make('my-skill/.DS_Store', '', { size: 5 * 1024 * 1024 + 1 }),
    ])
    expect((await screen.findByRole('alert')).textContent).toContain('A file is over 5 MB: .DS_Store.')
    expect(reads['my-skill/.DS_Store']).toBeUndefined()
    unmount()

    // A .DS_Store whose read fails: the message names it.
    unmount = await chooseAndCreate([
      make('my-skill/SKILL.md', 'the skill'),
      make('my-skill/.DS_Store', 'junk', { fails: true }),
    ])
    const unreadable = (await screen.findByRole('alert')).textContent
    expect(unreadable).toContain("Couldn't read .DS_Store. Choose the folder again.")
    expect(reads['my-skill/.DS_Store']).toBe(1)
    unmount()

    expect(posts).toEqual([])
  })

  it('shows the error and reads nothing when the chosen folder is over the limits', async () => {
    mockApi({})
    const { user } = renderApp('/skills/new')
    await screen.findByRole('heading', { name: 'New skill' })
    const big = new File(['x'], 'big.bin')
    Object.defineProperty(big, 'size', { value: 5 * 1024 * 1024 + 1 })
    Object.defineProperty(big, 'webkitRelativePath', { value: 'my-skill/big.bin' })
    // arrayBuffer would throw if the page tried to read the oversized file.
    big.arrayBuffer = () => {
      throw new Error('a file was read')
    }
    await user.upload(screen.getByLabelText('Folder'), [big])
    expect(await screen.findByText('A file is over 5 MB: big.bin.')).toBeTruthy()
    // Nothing was listed and no request went out.
    expect(screen.queryByLabelText('Include big.bin')).toBeNull()
    expect(screen.queryByRole('textbox', { name: 'Slug' })).toBeTruthy()
  })

  it('stays on the page with warnings and a link when the create has warnings', async () => {
    mockApi({
      'POST /api/v1/skills': () =>
        json(
          {
            skill: skill({ slug: 'warned' }),
            version: version({ version: 1 }),
            warnings: [{ code: 'missing_description', message: 'SKILL.md has no description.' }],
          },
          201,
        ),
    })
    const { user, router } = renderApp('/skills/new')
    await screen.findByRole('heading', { name: 'New skill' })
    await user.click(screen.getByRole('tab', { name: 'Upload a folder' }))
    const f = new File(['x'], 'SKILL.md', { type: 'text/plain' })
    Object.defineProperty(f, 'webkitRelativePath', { value: 'warned/SKILL.md' })
    await user.upload(screen.getByLabelText('Folder'), [f])
    await waitFor(() => expect((screen.getByLabelText('Slug') as HTMLInputElement).value).toBe('warned'))
    await user.click(screen.getByRole('button', { name: 'Create' }))
    expect(await screen.findByRole('link', { name: 'Open skill' })).toBeTruthy()
    expect(screen.getAllByRole('alert').some((n) => n.textContent?.includes('SKILL.md has no description.'))).toBe(true)
    expect(router.state.location.pathname).toBe('/skills/new')
  })
})

describe('history', () => {
  it('compares two versions: lists changed and mode rows, and Restore posts /versions/1/restore', async () => {
    const v1 = tree(
      [
        { path: 'SKILL.md', text: 'one\n', blob: HEX('1') },
        { path: 'run.sh', text: 'echo\n', mode: '0644', blob: HEX('2') },
      ],
      '8',
    )
    const v2 = tree(
      [
        { path: 'SKILL.md', text: 'two\n', blob: HEX('3') },
        { path: 'run.sh', text: 'echo\n', mode: '0755', blob: HEX('2') },
      ],
      '6',
    )
    const mock = mockApi({
      'GET /api/v1/skills/:slug': () =>
        json({ skill: skill({ current_version: 2 }), current: version({ version: 2, tree_sha256: v2.treeSha }) }),
      'GET /api/v1/skills/:slug/versions': () =>
        json({
          versions: [
            version({ id: 'v2id', version: 2, tree_sha256: v2.treeSha, message: 'second' }),
            version({ id: 'v1id', version: 1, tree_sha256: v1.treeSha, message: 'first' }),
          ],
        }),
      'GET /api/v1/blobs/:sha256': ({ params }: Record<string, any>) => bytes(blobBytes(params.sha256)),
      'POST /api/v1/skills/:slug/versions/:version/restore': () => json({ version: version({ version: 3 }) }, 201),
    })
    const { user } = renderApp('/skills/example-skill?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    // Default compare: v1 → v2. Changed rows for SKILL.md (changed) and run.sh (mode).
    expect(await screen.findByText('changed')).toBeTruthy()
    expect(screen.getByText('mode changed')).toBeTruthy()
    expect(screen.getByText(/0644 → 0755/)).toBeTruthy()

    // Show the diff of SKILL.md: a DiffView of the two bodies. The mode-only row has one too.
    const skillRow = screen.getByText('SKILL.md').closest('tr')!
    await user.click(within(skillRow).getByRole('button', { name: 'Show diff' }))
    await waitFor(() => expect(queryEditor(document, '.cm-mergeView')).toBeTruthy())

    // Restore the old version.
    const row = screen.getByText('first').closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Restore' }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Restore' }))
    await waitFor(() => {
      const post = mock.calls.find((c) => c.method === 'POST')
      expect(post).toBeTruthy()
      expect(post!.path).toBe('/api/v1/skills/example-skill/versions/1/restore')
    })
  })

  function restoreMock(getAfterPost: () => Response | null) {
    const t = tree([{ path: 'SKILL.md', text: 'one\n', blob: HEX('a') }], '8')
    let posts = 0
    const mock = mockApi({
      'GET /api/v1/skills/:slug': () => {
        const failed = getAfterPost()
        if (failed) return failed
        return json({ skill: skill({ current_version: 2 }), current: version({ version: posts > 0 ? 3 : 2, tree_sha256: t.treeSha }) })
      },
      'GET /api/v1/skills/:slug/versions': () =>
        json({
          versions: [
            version({ id: 'v2id', version: 2, tree_sha256: t.treeSha, message: 'second' }),
            version({ id: 'v1id', version: 1, tree_sha256: t.treeSha, message: 'first' }),
          ],
        }),
      'GET /api/v1/blobs/:sha256': ({ params }: Record<string, any>) => bytes(blobBytes(params.sha256)),
      'POST /api/v1/skills/:slug/versions/:version/restore': () => {
        posts++
        return json({ version: version({ version: 3 }) }, 201)
      },
    })
    return mock
  }

  it('the restore dialog says unsaved Files changes will be discarded when there are some', async () => {
    restoreMock(() => null)
    const { container, user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    typeInto(editorView(container), ', edited')
    await user.click(screen.getByRole('tab', { name: /History/ }))
    const row = (await screen.findByText('first')).closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Restore' }))
    const confirm = await screen.findByRole('alertdialog')
    expect(confirm.textContent).toContain('Your unsaved changes in the Files tab will be discarded.')
  })

  it('a failed refetch after a successful restore shows an alert instead of dropping the error', async () => {
    let afterPost = false
    restoreMock(() => (afterPost ? problem(500, 'internal', 'the database is unavailable') : null))
    const { user } = renderApp('/skills/example-skill?tab=history')
    const row = (await screen.findByText('first')).closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Restore' }))
    const confirm = await screen.findByRole('alertdialog')
    afterPost = true
    await user.click(within(confirm).getByRole('button', { name: 'Restore' }))
    await waitFor(() => expect(screen.getAllByRole('alert').some((n) => n.textContent?.includes('the database is unavailable'))).toBe(true))
  })
})

describe('archive and restore', () => {
  it('archives with DELETE and restores with POST unarchive', async () => {
    let archived = false
    const mock = mockApi({
      'GET /api/v1/skills/:slug': () =>
        json({
          skill: skill({ archived_at: archived ? '2026-01-02T00:00:00Z' : undefined }),
          current: version({}),
        }),
      'GET /api/v1/blobs/:sha256': () => bytes(toBytes(JSON.stringify([{ path: 'SKILL.md', mode: '0644', blob: HEX('a') }]))),
      'DELETE /api/v1/skills/:slug': () => {
        archived = true
        return json({ skill: skill({ archived_at: '2026-01-02T00:00:00Z' }) })
      },
      'POST /api/v1/skills/:slug/unarchive': () => {
        archived = false
        return json({ skill: skill() })
      },
    })
    const { user } = renderApp('/skills/example-skill')
    await screen.findByRole('heading', { name: /example-skill/ })
    await user.click(screen.getByRole('button', { name: 'Archive' }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Archive' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'DELETE')).toBe(true))
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Archived'))
    expect(await screen.findByText(/This skill is archived/)).toBeTruthy()

    await user.click(screen.getByRole('button', { name: 'Restore' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'POST' && c.path.endsWith('/unarchive'))).toBe(true))
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Restored'))
  })
})
