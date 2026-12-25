import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { bytes, json, mockApi, problem } from '@/test/fetch'
import { editorView, typeInto } from '@/test/editor'
import { renderApp } from '@/test/render'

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
  it('lists fragments with badges, size and version, and moves one down with a PATCH then a refetch', async () => {
    let order = [
      fragment({ slug: 'first', title: 'First rules', targets: null, position: 0, current_version: 3, size: 1536 }),
      fragment({ slug: 'second', title: 'Second rules', targets: ['claude-code'], position: 1000, size: 20 }),
    ]
    const mock = mockApi({
      'GET /api/v1/instructions': () => json({ instructions: order }),
      'PATCH /api/v1/instructions/:slug': ({ params, json: read }) => {
        const body = read()
        order = order
          .map((f) => (f.slug === params.slug ? { ...f, position: body.position as number } : f))
          .sort((a, b) => a.position - b.position)
        return json({ instruction: order.find((f) => f.slug === params.slug) })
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
    await waitFor(() => {
      const patch = mock.calls.find((c) => c.method === 'PATCH')
      expect(patch).toBeTruthy()
      expect(patch!.path).toBe('/api/v1/instructions/first')
      expect(JSON.parse(patch!.text)).toEqual({ position: 2000 })
    })
    await waitFor(() => expect(listGets()).toBeGreaterThan(before))
    expect(await screen.findByText('Order saved')).toBeTruthy()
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
    await waitFor(() => expect(container.querySelector('.cm-editor')).toBeTruthy())
    const view = editorView(container)
    expect(view.state.doc.toString()).toBe('a\r\nb  \n')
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
    await waitFor(() => expect(container.querySelector('.cm-editor')).toBeTruthy())
    const view = editorView(container)
    typeInto(view, ', edited')
    await user.click(screen.getByRole('button', { name: 'Save' }))

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('Someone else saved version 3 of this fragment')
    expect(alert.textContent).toContain('Your text is still here.')
    // My draft is untouched.
    expect(view.state.doc.toString()).toBe('mine, edited')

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
    await waitFor(() => expect(container.querySelector('.cm-editor')).toBeTruthy())
    const view = editorView(container)
    typeInto(view, ', edited')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByRole('button', { name: 'Use their version' })

    await user.click(screen.getByRole('button', { name: 'Use their version' }))
    await waitFor(() => expect(view.state.doc.toString()).toBe('theirs'))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save mine on top' })).toBeNull()
    // Nothing was saved on top of theirs.
    expect(mock.calls.filter((c) => c.method === 'POST')).toHaveLength(1)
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
    expect(view.state.doc.toString()).toBe(expected)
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
    expect(await screen.findByText(/Close to Codex's 32 KiB limit/)).toBeTruthy()
    first.unmount()
    vi.unstubAllGlobals()

    previewMock('x'.repeat(33000))
    renderApp('/instructions/rules?tab=preview')
    expect(await screen.findByText(/Over Codex's 32 KiB limit: the CLI won't write it\./)).toBeTruthy()
  })
})

describe('history', () => {
  it('compares two versions by fetching their blobs and renders a merge view', async () => {
    const mock = mockApi({
      'GET /api/v1/instructions/:slug': () =>
        detail(fragment({ current_version: 3 }), version({ version: 3 }), 'three'),
      'GET /api/v1/instructions/:slug/versions': () =>
        json({
          versions: [
            version({ version: 3, sha: HASH('c'), message: 'third' }),
            version({ version: 2, sha: HASH('b'), message: 'second' }),
            version({ version: 1, sha: HASH('a'), message: 'first' }),
          ],
        }),
      'GET /api/v1/blobs/:sha256': ({ params }) => {
        const text = params.sha256 === 'a'.repeat(64) ? 'one\ntwo\n' : 'three\n'
        return bytes(new TextEncoder().encode(text))
      },
    })
    const { container, user } = renderApp('/instructions/rules?tab=history')
    expect(await screen.findByText('first')).toBeTruthy()
    await user.selectOptions(screen.getByLabelText('Compare'), '1')
    await user.selectOptions(screen.getByLabelText('with'), '3')
    await waitFor(() => expect(container.querySelector('.cm-mergeView')).toBeTruthy())
    const blobGets = mock.calls.filter((c) => c.path.startsWith('/api/v1/blobs/')).map((c) => c.path)
    expect(blobGets).toContain(`/api/v1/blobs/${'a'.repeat(64)}`)
    expect(blobGets).toContain(`/api/v1/blobs/${'c'.repeat(64)}`)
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
    await waitFor(() => expect(container.querySelector('.cm-editor')).toBeTruthy())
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
