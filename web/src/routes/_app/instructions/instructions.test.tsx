import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { bytes, json, mockApi, problem } from '@/test/fetch'
import { editorView, queryEditor, typeInto } from '@/test/editor'
import { beforeUnloadBlocked, renderApp } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const HASH = (c: string) => `sha256:${c.repeat(64)}`

interface FragmentFields {
  slug?: string
  title?: string
  targets?: string[] | null
  position?: number
  current_version?: number
  size?: number
  archived_at?: string
}

function fragment(o: FragmentFields = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000f1',
    slug: 'rules',
    title: 'House rules',
    targets: null,
    position: 0,
    current_version: 1,
    size: 10,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

function version(o: { version?: number; sha?: string; message?: string; created_at?: string } = {}) {
  return {
    id: `00000000-0000-0000-0000-0000000000${(o.version ?? 1).toString().padStart(2, '0')}`,
    version: o.version ?? 1,
    body_sha256: o.sha ?? HASH('a'),
    message: o.message ?? '',
    created_at: o.created_at ?? '2026-01-01T00:00:00Z',
  }
}

function detail(f: ReturnType<typeof fragment>, v: ReturnType<typeof version>, body: string) {
  return json({ instruction: f, current: v, body })
}

function profile(o: Record<string, unknown> = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000p1',
    slug: 'personal',
    name: 'Personal',
    parent: null,
    targets: ['opencode', 'claude-code', 'codex', 'agents'],
    revision: 4,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

describe('instructions list', () => {
  it('lists fragments with badges, size and version, and moves one down with one PUT of the whole order, then a refetch', async () => {
    let order = [
      fragment({ slug: 'first', title: 'First rules', targets: null, position: 0, current_version: 3, size: 1536 }),
      fragment({ slug: 'second', title: 'Second rules', targets: ['claude-code'], position: 1000, size: 20 }),
      fragment({ slug: 'third', title: 'Third rules', targets: ['codex'], position: 2000 }),
    ]
    const mock = mockApi({
      'GET /api/v1/instructions': () => json({ instructions: order }),
      'PUT /api/v1/instructions/order': ({ json: read }) => {
        const slugs = read().slugs as string[]
        const positions = order.map((f) => f.position)
        order = slugs.map((slug, i) => ({ ...order.find((f) => f.slug === slug)!, position: positions[i] }))
        return json({ instructions: order })
      },
    })
    const { user } = renderApp('/instructions')
    expect(await screen.findByRole('link', { name: 'First rules' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Second rules' })).toBeTruthy()
    expect(screen.getByText('All tools')).toBeTruthy()
    expect(screen.getByText('Claude Code')).toBeTruthy()
    expect(screen.getByText('1.5 KiB')).toBeTruthy()
    expect(screen.getByText('v3')).toBeTruthy()

    const listGets = () => mock.calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/instructions').length
    const before = listGets()
    await user.click(screen.getByRole('button', { name: 'Move First rules down' }))
    expect(await screen.findByText('Order saved')).toBeTruthy()
    await waitFor(() => expect(listGets()).toBeGreaterThan(before))
    // One request (StrictMode included), with the whole new order; no PATCH.
    const puts = mock.calls.filter((c) => c.method === 'PUT')
    expect(puts).toHaveLength(1)
    expect(puts[0].path).toBe('/api/v1/instructions/order')
    expect(JSON.parse(puts[0].text)).toEqual({ slugs: ['second', 'first', 'third'] })
    expect(mock.calls.some((c) => c.method === 'PATCH')).toBe(false)
    // The table shows the new order.
    await waitFor(() =>
      expect(screen.getAllByRole('link', { name: /rules$/ }).map((l) => l.textContent)).toEqual([
        'Second rules',
        'First rules',
        'Third rules',
      ]),
    )
  })

  it('with "Show archived" on, a move sends only the non-archived fragments', async () => {
    const rows = [
      fragment({ slug: 'first', title: 'First rules', position: 0 }),
      fragment({ slug: 'old', title: 'Old rules', position: 0, archived_at: '2026-01-02T00:00:00Z' }),
      fragment({ slug: 'third', title: 'Third rules', position: 0 }),
    ]
    const mock = mockApi({
      'GET /api/v1/instructions': () => json({ instructions: rows }),
      'PUT /api/v1/instructions/order': () => json({ instructions: [rows[2], rows[0]] }),
    })
    const { user } = renderApp('/instructions?archived=true')
    expect(await screen.findByRole('link', { name: 'First rules' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Old rules' })).toBeTruthy()
    // Archived rows can't be moved.
    expect((screen.getByRole('button', { name: 'Move Old rules up' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Move Old rules down' }) as HTMLButtonElement).disabled).toBe(true)

    await user.click(screen.getByRole('button', { name: 'Move First rules down' }))
    expect(await screen.findByText('Order saved')).toBeTruthy()
    const puts = mock.calls.filter((c) => c.method === 'PUT').map((c) => JSON.parse(c.text))
    // first moves after third in the non-archived list; the archived one isn't part of the order.
    expect(puts).toEqual([{ slugs: ['third', 'first'] }])
  })

  it('on a 409 stale_order, says the list changed and shows the reloaded list', async () => {
    let order = [
      fragment({ slug: 'first', title: 'First rules', position: 0 }),
      fragment({ slug: 'second', title: 'Second rules', position: 1000 }),
    ]
    const mock = mockApi({
      'GET /api/v1/instructions': () => json({ instructions: order }),
      'PUT /api/v1/instructions/order': () => {
        // Someone else added a fragment meanwhile.
        order = [...order, fragment({ slug: 'added', title: 'Added rules', position: 2000 })]
        return problem(409, 'stale_order', 'the instruction fragments changed since the list was read (missing "added")')
      },
    })
    const { user } = renderApp('/instructions')
    expect(await screen.findByRole('link', { name: 'First rules' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Move Second rules up' }))

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toBe(
      'The list of fragments changed since it loaded, so the order wasn’t saved. It has been reloaded: check it and move again.',
    )
    expect(await screen.findByRole('link', { name: 'Added rules' })).toBeTruthy()
    expect(screen.queryByText('Order saved')).toBeNull()
    expect(mock.calls.filter((c) => c.method === 'PUT')).toHaveLength(1)
    // The next move starts from the reloaded list and clears the message.
    mock.calls.length = 0
    await user.click(screen.getByRole('button', { name: 'Move Added rules up' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(JSON.parse(mock.calls.find((c) => c.method === 'PUT')!.text)).toEqual({ slugs: ['first', 'added', 'second'] })
  })

  it('keeps the move buttons disabled after a 409 until the reloaded list has arrived', async () => {
    let order = [
      fragment({ slug: 'first', title: 'First rules', position: 0 }),
      fragment({ slug: 'second', title: 'Second rules', position: 1000 }),
    ]
    let releaseReload: () => void = () => {}
    let holdGets = false
    const mock = mockApi({
      'GET /api/v1/instructions': async () => {
        if (holdGets) await new Promise<void>((resolve) => (releaseReload = resolve))
        return json({ instructions: order })
      },
      'PUT /api/v1/instructions/order': () => {
        order = [...order, fragment({ slug: 'added', title: 'Added rules', position: 2000 })]
        holdGets = true
        return problem(409, 'stale_order', 'the instruction fragments changed since the list was read (missing "added")')
      },
    })
    const { user } = renderApp('/instructions')
    expect(await screen.findByRole('link', { name: 'First rules' })).toBeTruthy()
    const down = () => screen.getByRole('button', { name: 'Move First rules down' }) as HTMLButtonElement
    await user.click(down())
    // The PUT has failed and the reload is on its way, but hasn't arrived: the buttons stay disabled, and the
    // message that says the list was reloaded isn't shown yet.
    await waitFor(() => expect(mock.calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/instructions').length).toBeGreaterThan(1))
    expect(down().disabled).toBe(true)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('link', { name: 'Added rules' })).toBeNull()

    holdGets = false
    releaseReload()
    expect(await screen.findByRole('link', { name: 'Added rules' })).toBeTruthy()
    await waitFor(() => expect(down().disabled).toBe(false))
    expect((await screen.findByRole('alert')).textContent).toContain('It has been reloaded')
  })

  it('shows any other error from the server and refetches the list', async () => {
    const mock = mockApi({
      'GET /api/v1/instructions': () =>
        json({
          instructions: [
            fragment({ slug: 'first', title: 'First rules', position: 0 }),
            fragment({ slug: 'second', title: 'Second rules', position: 1000 }),
          ],
        }),
      'PUT /api/v1/instructions/order': () => problem(403, 'forbidden', 'this token needs the library:write scope'),
    })
    const { user } = renderApp('/instructions')
    expect(await screen.findByRole('link', { name: 'First rules' })).toBeTruthy()
    const listGets = () => mock.calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/instructions').length
    const before = listGets()
    await user.click(screen.getByRole('button', { name: 'Move First rules down' }))
    expect((await screen.findByRole('alert')).textContent).toContain('this token needs the library:write scope')
    await waitFor(() => expect(listGets()).toBeGreaterThan(before))
  })
})

describe('unsaved changes and beforeunload', () => {
  it('a clean page does not cancel beforeunload; an edit does', async () => {
    mockApi({
      'GET /api/v1/instructions/:slug': () => detail(fragment({ current_version: 2 }), version({ version: 2 }), 'old'),
    })
    const { container } = renderApp('/instructions/rules', { history: 'browser' })
    await screen.findByRole('heading', { name: /House rules/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    expect(beforeUnloadBlocked()).toBe(false)
    typeInto(editorView(container), 'x')
    await waitFor(() => expect(beforeUnloadBlocked()).toBe(true))
  })
})

describe('edit and save', () => {
  it('saves the body byte for byte with base_version and leaves out an empty note', async () => {
    let current = { version: 2, body: 'a\r\nb  \n', sha: HASH('1') }
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () =>
        detail(
          fragment({ current_version: current.version, size: current.body.length }),
          version({ version: current.version, sha: current.sha }),
          current.body,
        ),
      'POST /api/v1/instructions/:slug/versions': ({ json: read }) => {
        const sent = read()
        current = { version: 3, body: sent.body as string, sha: HASH('2') }
        return json({ version: version({ version: 3, sha: current.sha }) }, 201)
      },
    })
    const { container, user } = renderApp('/instructions/rules')
    await screen.findByRole('heading', { name: /House rules/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    const view = editorView(container)
    expect(view.state.sliceDoc()).toBe('a\r\nb  \n')
    typeInto(view, 'c')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Saved version 3.')).toBeTruthy()
    const post = mock.calls.find((c) => c.method === 'POST')
    expect(post).toBeTruthy()
    expect(post!.path).toBe('/api/v1/instructions/rules/versions')
    const sent = JSON.parse(post!.text)
    expect(sent).toEqual({ body: 'a\r\nb  \nc', base_version: 2 })
    expect('message' in sent).toBe(false)
  })

  it('on a 409 stale_version, keeps the draft and lets me save mine on top with the new base', async () => {
    let current = { version: 2, body: 'mine', sha: HASH('1') }
    let posts = 0
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () => {
        if (posts === 1) current = { version: 3, body: 'theirs', sha: HASH('3') }
        return detail(
          fragment({ current_version: current.version, size: current.body.length }),
          version({ version: current.version, sha: current.sha }),
          current.body,
        )
      },
      'POST /api/v1/instructions/:slug/versions': ({ json: read }) => {
        posts++
        const sent = read()
        if (posts === 1) return problem(409, 'stale_version', 'base_version 2 is stale; the current version is 3')
        expect(sent.base_version).toBe(3)
        return json({ version: version({ version: 4, sha: HASH('4') }) }, 201)
      },
    })
    const { container, user } = renderApp('/instructions/rules')
    await screen.findByRole('heading', { name: /House rules/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    const view = editorView(container)
    typeInto(view, ', edited')
    await user.click(screen.getByRole('button', { name: 'Save' }))

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('Someone else saved version 3 of this fragment')
    expect(alert.textContent).toContain('Your text is still here.')
    // My draft is untouched.
    expect(view.state.sliceDoc()).toBe('mine, edited')

    await user.click(screen.getByRole('button', { name: 'Save mine on top' }))
    expect(await screen.findByText('Saved version 4.')).toBeTruthy()
    const saves = mock.calls.filter((c) => c.method === 'POST')
    expect(saves).toHaveLength(2)
    expect(JSON.parse(saves[1].text)).toEqual({ body: 'mine, edited', base_version: 3 })
  })

  it('on a 409 stale_version, "Use their version" replaces the draft with theirs', async () => {
    let current = { version: 2, body: 'mine', sha: HASH('1') }
    let posts = 0
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () => {
        if (posts === 1) current = { version: 3, body: 'theirs', sha: HASH('3') }
        return detail(
          fragment({ current_version: current.version, size: current.body.length }),
          version({ version: current.version, sha: current.sha }),
          current.body,
        )
      },
      'POST /api/v1/instructions/:slug/versions': () => {
        posts++
        return problem(409, 'stale_version', 'base_version 2 is stale; the current version is 3')
      },
    })
    const { container, user } = renderApp('/instructions/rules')
    await screen.findByRole('heading', { name: /House rules/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    const view = editorView(container)
    typeInto(view, ', edited')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByRole('button', { name: 'Use their version' })

    await user.click(screen.getByRole('button', { name: 'Use their version' }))
    await waitFor(() => expect(view.state.sliceDoc()).toBe('theirs'))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save mine on top' })).toBeNull()
    // Nothing was saved on top of theirs.
    expect(mock.calls.filter((c) => c.method === 'POST')).toHaveLength(1)
  })

  it('resets the draft when the slug changes, so a save goes to the new fragment with its own text and base', async () => {
    const bodies: Record<string, { version: number; body: string; sha: string }> = {
      a: { version: 2, body: 'alpha body', sha: HASH('1') },
      b: { version: 5, body: 'beta body', sha: HASH('2') },
    }
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': ({ params }) => {
        const cur = bodies[params.slug]
        return detail(
          fragment({ slug: params.slug, title: params.slug === 'a' ? 'Alpha' : 'Beta', current_version: cur.version }),
          version({ version: cur.version, sha: cur.sha }),
          cur.body,
        )
      },
      'POST /api/v1/instructions/:slug/versions': ({ json: read }) =>
        json({ version: version({ version: read().base_version + 1, sha: HASH('9') }) }, 201),
    })
    const { container, router, user } = renderApp('/instructions/a')
    await screen.findByRole('heading', { name: /Alpha/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    expect(editorView(container).state.sliceDoc()).toBe('alpha body')

    await router.navigate({ to: '/instructions/$slug', params: { slug: 'b' } })
    await screen.findByRole('heading', { name: /Beta/ })
    await waitFor(() => expect(editorView(container).state.sliceDoc()).toBe('beta body'))
    expect(editorView(container).state.sliceDoc()).toBe('beta body')

    typeInto(editorView(container), '!')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Saved version 6.')).toBeTruthy()
    const post = mock.calls.find((c) => c.method === 'POST')
    expect(post!.path).toBe('/api/v1/instructions/b/versions')
    expect(JSON.parse(post!.text)).toEqual({ body: 'beta body!', base_version: 5 })
  })

  it('on a 409 stale_version whose refetch fails, shows the refetch error and says the draft is kept', async () => {
    let gets = 0
    mockApi({
      'GET /api/v1/instructions/:slug': () => {
        gets++
        if (gets > 1) return problem(500, 'internal', 'the database is unavailable')
        return detail(fragment({ current_version: 2 }), version({ version: 2 }), 'mine')
      },
      'POST /api/v1/instructions/:slug/versions': () =>
        problem(409, 'stale_version', 'base_version 2 is stale; the current version is 3'),
    })
    const { container, user } = renderApp('/instructions/rules')
    await screen.findByRole('heading', { name: /House rules/ })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    const view = editorView(container)
    typeInto(view, ', edited')
    await user.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => {
      const alerts = screen.getAllByRole('alert').map((n) => n.textContent)
      expect(alerts.join('\n')).toContain('Someone else saved a newer version while you were editing. Your text is still here.')
      expect(alerts.join('\n')).toContain('the database is unavailable')
    })
    // The draft is unchanged and can still be saved.
    expect(view.state.sliceDoc()).toBe('mine, edited')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy())
  })
})

describe('preview', () => {
  function previewMock(content: string) {
    return mockApi({
      'GET /api/v1/instructions/:slug': () =>
        detail(fragment({ current_version: 2 }), version({ version: 2 }), 'Be kind.'),
      'GET /api/v1/profiles': () =>
        json({ profiles: [profile({ targets: ['opencode', 'claude-code', 'codex'] })] }),
      'GET /api/v1/profiles/:slug/items': () =>
        json({
          revision: 4,
          items: [{ kind: 'instruction_fragment', ref_slug: 'rules', ref_label: 'House rules', mode: 'include' }],
        }),
      'GET /api/v1/profiles/:slug/instructions/:target': ({ params }) =>
        json({
          profile: 'personal',
          target: params.target,
          revision: 4,
          content: params.target === 'codex' ? content : `header for ${params.target}\n`,
          sha256: HASH('9'),
        }),
    })
  }

  it('renders one card per target except agents, and shows the Codex block with its size', async () => {
    const content = 'Be kind.\n\nBe brief.\n'
    const mock = previewMock(content)
    renderApp('/instructions/rules?tab=preview')
    expect(await screen.findByRole('heading', { name: /OpenCode/ })).toBeTruthy()
    expect(screen.getByRole('heading', { name: /Claude Code/ })).toBeTruthy()
    expect(screen.getByRole('heading', { name: /Codex/ })).toBeTruthy()
    expect(screen.queryByRole('heading', { name: /~\/\.agents/ })).toBeNull()

    const renders = mock.calls.filter((c) => c.path.startsWith('/api/v1/profiles/') && c.path.includes('/instructions/'))
    expect(renders.map((c) => c.path).sort()).toEqual([
      '/api/v1/profiles/personal/instructions/claude-code',
      '/api/v1/profiles/personal/instructions/codex',
      '/api/v1/profiles/personal/instructions/opencode',
    ])

    const codexSection = screen.getByRole('heading', { name: /Codex/ }).closest('section')!
    const view = editorView(codexSection)
    const expected = `<!-- quiver:begin -->\n${content}<!-- quiver:end -->\n`
    expect(view.state.sliceDoc()).toBe(expected)
    expect(codexSection.textContent).toContain(`${expected.length} B`)
  })

  it('notes that ~/.agents has no instructions file and renders no card for it', async () => {
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () => detail(fragment(), version(), 'Be kind.'),
      'GET /api/v1/profiles': () => json({ profiles: [profile({ targets: ['opencode', 'agents'] })] }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 4, items: [] }),
      'GET /api/v1/profiles/:slug/instructions/:target': ({ params }) =>
        json({ profile: 'personal', target: params.target, revision: 4, content: 'x\n', sha256: HASH('9') }),
    })
    renderApp('/instructions/rules?tab=preview')
    expect(await screen.findByText(/~\/\.agents: no tool reads instructions there/)).toBeTruthy()
    expect(screen.queryByRole('heading', { name: /~\/\.agents/ })).toBeNull()
    await waitFor(() =>
      expect(mock.calls.filter((c) => c.path.startsWith('/api/v1/profiles/') && c.path.includes('/instructions/')).map((c) => c.path)).toEqual([
        '/api/v1/profiles/personal/instructions/opencode',
      ]),
    )
  })

  it('warns when the Codex block is close to 32 KiB and errors when it is over', async () => {
    // 29,000 bytes of body + the markers is under 32 KiB but past the 28 KiB warning line.
    previewMock('x'.repeat(29000))
    const first = renderApp('/instructions/rules?tab=preview')
    const warn = await screen.findByText(/Close to Codex's 32 KiB limit/)
    // 29,000 bytes of body + the block markers and newlines = 29,042 bytes, in binary units: "28.4 KiB of 32 KiB".
    expect(warn.textContent).toContain('(28.4 KiB of 32 KiB)')
    first.unmount()
    vi.unstubAllGlobals()

    previewMock('x'.repeat(33000))
    renderApp('/instructions/rules?tab=preview')
    expect(await screen.findByText(/Over Codex's 32 KiB limit: the CLI won't write it\./)).toBeTruthy()
  })
})

describe('history', () => {
  const texts: Record<string, string> = {
    a: 'one\ntwo\n',
    b: 'one\ntwo\nthree\n',
    c: 'three\n',
  }

  function versionsMock(blobHandler?: (hex: string) => Response) {
    return mockApi({
      'GET /api/v1/instructions/:slug': () =>
        detail(fragment({ slug: 'rules', current_version: 3 }), version({ version: 3 }), 'three'),
      'GET /api/v1/instructions/:slug/versions': () =>
        json({
          versions: [
            version({ version: 3, sha: HASH('c'), message: 'third' }),
            version({ version: 2, sha: HASH('b'), message: 'second' }),
            version({ version: 1, sha: HASH('a'), message: 'first' }),
          ],
        }),
      'GET /api/v1/blobs/:sha256': ({ params }) => {
        if (blobHandler) return blobHandler(params.sha256)
        const letter = params.sha256[0]
        return bytes(new TextEncoder().encode(texts[letter] ?? ''))
      },
    })
  }

  it('opening History fetches only the two compared blobs and renders a merge view', async () => {
    const mock = versionsMock()
    const { container, user } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    // Defaults: v2 against v3 (the previous version and the current one).
    await waitFor(() => expect(queryEditor(container, '.cm-mergeView')).toBeTruthy())
    expect(mock.calls.filter((c) => c.path.startsWith('/api/v1/blobs/')).map((c) => c.path).sort()).toEqual([
      `/api/v1/blobs/${'b'.repeat(64)}`,
      `/api/v1/blobs/${'c'.repeat(64)}`,
    ])
    await user.selectOptions(screen.getByLabelText('Compare'), '1')
    await waitFor(() => expect(queryEditor(container, '.cm-mergeView')).toBeTruthy())
    const blobGets = mock.calls.filter((c) => c.path.startsWith('/api/v1/blobs/')).map((c) => c.path)
    expect(blobGets).toContain(`/api/v1/blobs/${'a'.repeat(64)}`)
    expect(blobGets).toContain(`/api/v1/blobs/${'c'.repeat(64)}`)
    // v2 and v3 were already fetched; v1 is fetched by the compare, not by the list.
    expect(blobGets.filter((p) => p === `/api/v1/blobs/${'a'.repeat(64)}`)).toHaveLength(1)
  })

  it('"Load into editor" fetches the version on click and puts its text in the editor', async () => {
    const mock = versionsMock()
    const { container, user, router } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    // Let the compare fetch its two blobs first, then look at what "Load into editor" on v1 adds.
    await waitFor(() => expect(queryEditor(container, '.cm-mergeView')).toBeTruthy())
    const before = mock.calls.filter((c) => c.path === `/api/v1/blobs/${'a'.repeat(64)}`).length
    expect(before).toBe(0)

    const row = screen.getByText('first').closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Load into editor' }))
    await waitFor(() =>
      expect(mock.calls.filter((c) => c.path === `/api/v1/blobs/${'a'.repeat(64)}`).length).toBe(1),
    )
    await waitFor(() => expect(router.state.location.search).not.toEqual(expect.objectContaining({ tab: 'history' })))
    await waitFor(() => expect(editorView(container).state.sliceDoc()).toBe(texts.a))
  })

  it('shows an error when a version\'s blob is missing', async () => {
    versionsMock((hex) => (hex[0] === 'a' ? problem(404, 'not_found', 'no such blob') : bytes(new TextEncoder().encode('x\n'))))
    const { user } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    const row = screen.getByText('first').closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Load into editor' }))
    expect(await screen.findByText('no such blob')).toBeTruthy()
  })

  it('shows an error instead of loading a version that is not UTF-8 text', async () => {
    // Only v1 is corrupt; the compare (v2 vs v3) still works, so the message comes from the row click alone.
    versionsMock((hex) => {
      if (hex[0] === 'a') return bytes(new Uint8Array([0xc3, 0x28]))
      return bytes(new TextEncoder().encode(hex[0] === 'b' ? 'x\n' : 'x\ny\n'))
    })
    const { container, router, user } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    await waitFor(() => expect(queryEditor(container, '.cm-mergeView')).toBeTruthy())
    const row = screen.getByText('first').closest('tr')!
    await user.click(within(row).getByRole('button', { name: 'Load into editor' }))
    expect(await screen.findByText(/This version isn’t UTF-8 text/)).toBeTruthy()
    // It stays on History and the draft was not replaced.
    expect(router.state.location.search).toEqual(expect.objectContaining({ tab: 'history' }))
    await user.click(screen.getByRole('tab', { name: /Edit/ }))
    await waitFor(() => expect(editorView(container).state.sliceDoc()).toBe('three'))
  })

  it('shows an error in the compare view when a compared version is not UTF-8 text', async () => {
    versionsMock((hex) => (hex[0] === 'c' ? bytes(new Uint8Array([0x00, 0x01])) : bytes(new TextEncoder().encode('x\n'))))
    const { container } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    expect(await screen.findByText(/This version isn’t UTF-8 text/)).toBeTruthy()
    expect(queryEditor(container, '.cm-mergeView')).toBeNull()
  })
})

describe('archive with step-up', () => {
  function archiveMock() {
    let archived = false
    let refusedOnce = false
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () => {
        const f = fragment({ archived_at: archived ? '2026-01-02T00:00:00Z' : undefined })
        return detail(f, version(), 'Be kind.')
      },
      'DELETE /api/v1/instructions/:slug': () => {
        if (!refusedOnce) {
          refusedOnce = true
          return problem(403, 'step_up_required', 'confirm it is you')
        }
        archived = true
        return json({ instruction: fragment({ archived_at: '2026-01-02T00:00:00Z' }) })
      },
      'POST /api/v1/auth/step-up': () => json({}),
    })
    return mock
  }

  it('asks for a code, retries the DELETE, announces Archived and shows the Restore banner', async () => {
    const mock = archiveMock()
    const { user } = renderApp('/instructions/rules?tab=settings')
    await screen.findByRole('heading', { name: /House rules/ })
    await user.click(screen.getByRole('button', { name: 'Archive' }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Archive' }))

    const stepUp = await screen.findByRole('dialog')
    await user.type(within(stepUp).getByLabelText(/Code from your authenticator app/), '123456')
    await user.click(within(stepUp).getByRole('button', { name: 'Confirm' }))

    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Archived'))
    await waitFor(() => {
      const banner = screen.getByText(/This fragment is archived/).closest('div')!
      expect(within(banner).getByRole('button', { name: 'Restore' })).toBeTruthy()
    })
    const stepUpPost = mock.calls.find((c) => c.method === 'POST' && c.path === '/api/v1/auth/step-up')
    expect(stepUpPost).toBeTruthy()
    expect(JSON.parse(stepUpPost!.text)).toEqual({ code: '123456' })
    expect(mock.calls.filter((c) => c.method === 'DELETE')).toHaveLength(2)
  })

  it('the Settings tab Restore restores immediately, with no confirmation dialog (same as the banner)', async () => {
    let archived = true
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () => detail(fragment({ archived_at: archived ? '2026-01-02T00:00:00Z' : undefined }), version(), 'Be kind.'),
      'POST /api/v1/instructions/:slug/unarchive': () => {
        archived = false
        return json({ instruction: fragment() })
      },
    })
    const { user } = renderApp('/instructions/rules?tab=settings')
    await screen.findByRole('heading', { name: /House rules/ })
    const section = screen.getByRole('heading', { name: 'Restore', level: 2 }).closest('section')!
    await user.click(within(section).getByRole('button', { name: 'Restore' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'POST' && c.path === '/api/v1/instructions/rules/unarchive')).toBe(true))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Restored'))
  })

  it('cancelling the step-up shows no error and keeps the fragment as it was', async () => {
    const mock = archiveMock()
    const { user } = renderApp('/instructions/rules?tab=settings')
    await screen.findByRole('heading', { name: /House rules/ })
    await user.click(screen.getByRole('button', { name: 'Archive' }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Archive' }))
    const stepUp = await screen.findByRole('dialog')
    await user.click(within(stepUp).getByRole('button', { name: 'Cancel' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByText(/This fragment is archived/)).toBeNull()
    expect(mock.calls.filter((c) => c.method === 'DELETE')).toHaveLength(1)
  })
})

describe('settings', () => {
  function settingsMock(initial: { title?: string; targets?: string[] | null } = {}) {
    let current = fragment({ title: initial.title ?? 'House rules', targets: initial.targets ?? null, current_version: 2 })
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () =>
        detail(current, version({ version: 2 }), 'Be kind.'),
      'PATCH /api/v1/instructions/:slug': ({ json: read }) => {
        current = { ...current, ...read() }
        return json({ instruction: current })
      },
    })
    return mock
  }

  it('sends only the title when only the title changed', async () => {
    const mock = settingsMock()
    const { user } = renderApp('/instructions/rules?tab=settings')
    await screen.findByRole('heading', { name: /House rules/ })
    // Nothing changed: Save is disabled.
    expect((screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true)
    await user.clear(screen.getByLabelText('Title'))
    await user.type(screen.getByLabelText('Title'), 'New')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => {
      const patch = mock.calls.find((c) => c.method === 'PATCH')
      expect(patch).toBeTruthy()
      expect(patch!.path).toBe('/api/v1/instructions/rules')
      expect(JSON.parse(patch!.text)).toEqual({ title: 'New' })
    })
    expect(await screen.findByRole('status').then((n) => n.textContent)).toBe('Saved')
  })

  it('sends only the targets when only the scope changed', async () => {
    const mock = settingsMock({ targets: ['opencode'] })
    const { user } = renderApp('/instructions/rules?tab=settings')
    await screen.findByRole('heading', { name: /House rules/ })
    await user.click(screen.getByLabelText('Claude Code'))
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => {
      const patch = mock.calls.find((c) => c.method === 'PATCH')
      expect(patch).toBeTruthy()
      expect(JSON.parse(patch!.text)).toEqual({ targets: ['opencode', 'claude-code'] })
    })
  })
})

describe('create', () => {
  it('posts the exact typed body at nextPosition', async () => {
    const mock = mockApi({
      'GET /api/v1/instructions': () =>
        json({ instructions: [fragment({ slug: 'existing', position: 1000, current_version: 1 })] }),
      'POST /api/v1/instructions': ({ json: read }) => {
        const sent = read()
        return json(
          {
            instruction: fragment({ slug: sent.slug, title: sent.title, position: sent.position }),
            version: version(),
          },
          201,
        )
      },
      'GET /api/v1/instructions/:slug': () =>
        detail(fragment({ slug: 'polite', title: 'Polite' }), version(), 'Be kind.\r\n'),
    })
    const { container, user, router } = renderApp('/instructions/new')
    await screen.findByRole('heading', { name: 'New instruction fragment' })
    await waitFor(() => expect(queryEditor(container, '.cm-editor')).toBeTruthy())
    await user.type(screen.getByLabelText('Slug'), 'polite')
    await user.type(screen.getByLabelText('Title'), 'Polite')
    typeInto(editorView(container), 'Be kind.\r\n')
    await user.click(screen.getByRole('button', { name: 'Create' }))

    await waitFor(() => {
      const post = mock.calls.find((c) => c.method === 'POST')
      expect(post).toBeTruthy()
      expect(post!.path).toBe('/api/v1/instructions')
      expect(JSON.parse(post!.text)).toEqual({
        slug: 'polite',
        title: 'Polite',
        position: 2000,
        body: 'Be kind.\r\n',
      })
    })
    await waitFor(() => expect(router.state.location.pathname).toBe('/instructions/polite'))
    // "Created version 1" arrives with the detail page, in its status line.
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Created version 1'))
  })

  it('shows the server detail for a 409 slug_taken', async () => {
    mockApi({
      'GET /api/v1/instructions': () => json({ instructions: [] }),
      'POST /api/v1/instructions': () =>
        problem(409, 'slug_taken', 'an instruction fragment with slug "polite" already exists'),
    })
    const { user } = renderApp('/instructions/new')
    await screen.findByRole('heading', { name: 'New instruction fragment' })
    await user.type(screen.getByLabelText('Slug'), 'polite')
    await user.type(screen.getByLabelText('Title'), 'Polite')
    await user.click(screen.getByRole('button', { name: 'Create' }))
    expect(await screen.findByText(/an instruction fragment with slug "polite" already exists/)).toBeTruthy()
  })
})
