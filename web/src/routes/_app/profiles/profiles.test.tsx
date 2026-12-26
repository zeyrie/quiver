import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { json, mockApi, problem, type Handler } from '@/test/fetch'
import { beforeUnloadBlocked, renderApp } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const H = (c: string) => `sha256:${c.repeat(64)}`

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

function fragment(o: Record<string, unknown> = {}) {
  return {
    id: '00000000-0000-0000-0000-0000000000f1',
    slug: 'rules',
    title: 'House rules',
    targets: null,
    position: 0,
    current_version: 1,
    size: 10,
    body_sha256: H('a'),
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

function item(o: Record<string, unknown> = {}) {
  return {
    id: `item-${(o.kind as string) ?? 'skill'}-${(o.ref_id as string) ?? 'a'}-${(o.mode as string) ?? 'include'}`,
    kind: 'skill',
    ref_id: '00000000-0000-0000-0000-0000000000a1',
    ref_slug: 'existing-skill',
    ref_label: 'Existing skill',
    mode: 'include',
    pin: null,
    settings: {},
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...o,
  }
}

/** What the server's item list would call a reference, for a PUT input that only carries its ID. */
function slugOf(it: Record<string, unknown>): string {
  const table: Record<string, string> = {
    '00000000-0000-0000-0000-0000000000a1': 'existing-skill',
    '00000000-0000-0000-0000-0000000000a2': 'new-skill',
    '00000000-0000-0000-0000-0000000000f1': 'rules',
  }
  return table[it.ref_id as string] ?? 'unknown'
}

function machine(o: Record<string, unknown> = {}) {
  return {
    id: `m-${(o.label as string) ?? '1'}`,
    label: 'Laptop',
    hostname: 'laptop.local',
    platform: 'darwin/arm64',
    status: 'active',
    profile: 'personal',
    fingerprint: 'KQ7M-D2XR-9TBF-4WNA',
    approved_at: '2026-01-01T00:00:00Z',
    created_at: '2026-01-01T00:00:00Z',
    last_seen_at: '2026-01-01T00:00:00Z',
    last_report_at: null,
    last_applied_revision: null,
    revoke_note: '',
    revoke_reason: null,
    revoked_at: null,
    enrolled_ip: null,
    cli_version: '',
    doctor: { conflicts: [], drift: [], errors: [], skipped: [], plain_text_secrets: null },
    local_skills: [],
    vault_generation: null,
    vault_requested_at: null,
    ...o,
  }
}

describe('profiles list', () => {
  it('shows rows with slug, parent, targets, revision and active machine count', async () => {
    mockApi({
      'GET /api/v1/profiles': () =>
        json({
          profiles: [
            profile({ slug: 'base', name: 'Base', revision: 2 }),
            profile({ slug: 'personal', name: 'Personal', parent: 'base', targets: ['opencode', 'claude-code'] }),
          ],
        }),
      'GET /api/v1/machines': () =>
        json({
          machines: [
            machine({ label: 'Laptop', profile: 'personal' }),
            machine({ label: 'Desk', profile: 'personal', status: 'revoked', revoke_reason: 'user' }),
            machine({ label: 'Other', profile: 'base' }),
          ],
        }),
    })
    renderApp('/profiles')
    expect(await screen.findByRole('link', { name: 'Personal' })).toBeTruthy()
    const rows = screen.getAllByRole('row')
    const personal = rows.find((r) => within(r).queryByRole('link', { name: 'Personal' }))!
    expect(within(personal).getByText('personal')).toBeTruthy()
    expect(within(personal).getByRole('link', { name: 'Base' })).toBeTruthy()
    expect(within(personal).getByText('OpenCode')).toBeTruthy()
    expect(within(personal).getByText('Claude Code')).toBeTruthy()
    expect(within(personal).getByText('4')).toBeTruthy()
    // Active machines on personal: 1 (the revoked one doesn't count).
    expect(within(personal).getByText('1')).toBeTruthy()
    const base = rows.find((r) => within(r).queryByRole('link', { name: 'Base' }) && within(r).queryByText('base'))!
    expect(within(base).getByText('2')).toBeTruthy()
  })

  it('creates a profile from the dialog and navigates to it', async () => {
    const mock = mockApi({
      'GET /api/v1/profiles': () => json({ profiles: [] }),
      'GET /api/v1/machines': () => json({ machines: [] }),
      'POST /api/v1/profiles': ({ json: read }) => json({ profile: profile(read()) }, 201),
      'GET /api/v1/profiles/:slug': () =>
        json({ profile: profile({ slug: 'work', name: 'Work', targets: ['opencode', 'codex'] }) }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 1, items: [] }),
    })
    const { user, router } = renderApp('/profiles')
    await screen.findByRole('heading', { name: 'Profiles' })
    await user.click(screen.getByRole('link', { name: /New profile/ }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Slug'), 'work')
    await user.type(within(dialog).getByLabelText('Name'), 'Work')
    await user.click(within(dialog).getByLabelText('~/.agents'))
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'POST')).toBe(true))
    const post = mock.calls.find((c) => c.method === 'POST')!
    const sent = JSON.parse(post.text)
    expect(sent.slug).toBe('work')
    expect(sent.name).toBe('Work')
    expect('parent' in sent).toBe(false)
    expect(sent.targets).toEqual(['opencode', 'claude-code', 'codex'])
    await waitFor(() => expect(router.state.location.pathname).toBe('/profiles/work'))
  })

  it('shows a 409 slug_taken from the create dialog', async () => {
    mockApi({
      'GET /api/v1/profiles': () => json({ profiles: [] }),
      'GET /api/v1/machines': () => json({ machines: [] }),
      'POST /api/v1/profiles': () => problem(409, 'slug_taken', 'a profile with slug "work" already exists'),
    })
    const { user } = renderApp('/profiles?new=true')
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Slug'), 'work')
    await user.type(within(dialog).getByLabelText('Name'), 'Work')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    expect(await within(dialog).findByText('That slug is already used.')).toBeTruthy()
    expect(within(dialog).getByText('a profile with slug "work" already exists')).toBeTruthy()
  })
})

describe('profile items', () => {
  function itemsMock(opts: { own: unknown[]; parent?: unknown[]; parentSlug?: string | null; put?: Handler }) {
    const skills = [
      skill({ id: '00000000-0000-0000-0000-0000000000a1', slug: 'existing-skill' }),
      skill({ id: '00000000-0000-0000-0000-0000000000a2', slug: 'new-skill', description: 'A new one' }),
    ]
    const fragments = [fragment()]
    return mockApi({
      'GET /api/v1/profiles': () => json({ profiles: [profile({ slug: 'personal', parent: opts.parentSlug ?? null })] }),
      'GET /api/v1/profiles/:slug': () =>
        json({ profile: profile({ slug: 'personal', parent: opts.parentSlug ?? null }) }),
      'GET /api/v1/profiles/:slug/items': ({ params }) =>
        json({
          revision: params.slug === 'base' ? 2 : 4,
          items: params.slug === 'base' ? (opts.parent ?? []) : opts.own,
        }),
      'PUT /api/v1/profiles/:slug/items': (req) => {
        if (opts.put) return opts.put(req)
        const body = req.json()
        return json({
          revision: (body.base_revision as number) + 1,
          items: (body.items as Record<string, unknown>[]).map((it, i) => item({ ...it, id: `saved-${i}`, ref_slug: it.ref_slug ?? slugOf(it) })),
        })
      },
      'GET /api/v1/skills': () => json({ skills }),
      'GET /api/v1/instructions': () => json({ instructions: fragments }),
    })
  }

  it('adds a skill with the picker and saves base_revision and all items, keeping the existing pin and settings', async () => {
    const pinned = item({
      id: 'item-pinned',
      kind: 'skill',
      ref_id: '00000000-0000-0000-0000-0000000000a1',
      ref_slug: 'existing-skill',
      pin: { version: 2 },
      settings: { keep: true },
    })
    const mock = itemsMock({ own: [pinned] })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('pinned v 2')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: /Add a skill/ }))
    const combo = await screen.findByRole('combobox')
    await user.type(combo, 'new-skill')
    await user.keyboard('{Enter}')
    await user.click(screen.getByRole('button', { name: 'Save items' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'PUT')).toBe(true))
    const put = mock.calls.find((c) => c.method === 'PUT')!
    expect(put.path).toBe('/api/v1/profiles/personal/items')
    const sent = JSON.parse(put.text)
    expect(sent.base_revision).toBe(4)
    const items = sent.items as Record<string, unknown>[]
    expect(items.some((i) => i.ref_id === '00000000-0000-0000-0000-0000000000a1' && i.pin && (i.pin as any).version === 2 && (i.settings as any).keep === true)).toBe(true)
    expect(items.some((i) => i.ref_id === '00000000-0000-0000-0000-0000000000a2' && i.mode === 'include' && i.kind === 'skill')).toBe(true)
    expect(await screen.findByText('Saved, revision 5')).toBeTruthy()
  })

  it('excludes an inherited item: the PUT holds an exclude row for it', async () => {
    const inherited = item({
      id: 'parent-item',
      kind: 'instruction_fragment',
      ref_id: '00000000-0000-0000-0000-0000000000f1',
      ref_slug: 'rules',
      ref_label: 'House rules',
      mode: 'include',
    })
    const mock = itemsMock({ own: [], parent: [inherited], parentSlug: 'base' })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('inherited')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Exclude rules here' }))
    await user.click(screen.getByRole('button', { name: 'Save items' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'PUT')).toBe(true))
    const sent = JSON.parse(mock.calls.find((c) => c.method === 'PUT')!.text)
    expect(sent.items).toEqual([
      { kind: 'instruction_fragment', ref_id: '00000000-0000-0000-0000-0000000000f1', mode: 'exclude', settings: {} },
    ])
    expect(await screen.findByText('excluded')).toBeTruthy()
  })

  it('a clean page does not cancel beforeunload; an unsaved item change does', async () => {
    const own = [
      item({
        id: 'own-a1',
        kind: 'skill',
        ref_id: '00000000-0000-0000-0000-0000000000a1',
        ref_slug: 'existing-skill',
      }),
    ]
    itemsMock({ own })
    const { user } = renderApp('/profiles/personal', { history: 'browser' })
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('existing-skill')).toBeTruthy()
    expect(beforeUnloadBlocked()).toBe(false)
    await user.click(screen.getByRole('button', { name: 'Remove existing-skill' }))
    await waitFor(() => expect(beforeUnloadBlocked()).toBe(true))
  })

  it('marks an archived skill or fragment already in the profile with an Archived badge, and the picker leaves archived ones out', async () => {
    const archivedSkill = skill({ id: '00000000-0000-0000-0000-0000000000a1', slug: 'existing-skill', archived_at: '2026-01-02T00:00:00Z' })
    const openSkill = skill({ id: '00000000-0000-0000-0000-0000000000a2', slug: 'new-skill', description: 'A new one' })
    const archivedFrag = fragment({ archived_at: '2026-01-02T00:00:00Z' })
    const own = [
      item({ id: 'own-a1', kind: 'skill', ref_id: archivedSkill.id, ref_slug: 'existing-skill' }),
      item({ id: 'own-f1', kind: 'instruction_fragment', ref_id: archivedFrag.id, ref_slug: 'rules', ref_label: 'House rules' }),
    ]
    mockApi({
      'GET /api/v1/profiles': () => json({ profiles: [profile()] }),
      'GET /api/v1/profiles/:slug': () => json({ profile: profile() }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 4, items: own }),
      'GET /api/v1/skills': ({ query }) => json({ skills: query.get('include_archived') === 'true' ? [archivedSkill, openSkill] : [openSkill] }),
      'GET /api/v1/instructions': () => json({ instructions: [archivedFrag] }),
    })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('existing-skill')).toBeTruthy()
    // Two rows: the archived skill and the archived fragment (the fragment list always includes archived, so it
    // shows in the table and is badged).
    expect(screen.getAllByText('Archived')).toHaveLength(2)
    // The picker offers only what can still be added: the open skill; existing-skill and rules are archived (or
    // already included).
    await user.click(screen.getByRole('button', { name: /Add a skill/ }))
    const combo = await screen.findByRole('combobox')
    await user.type(combo, 'existing-skill')
    expect(screen.queryByRole('option', { name: /existing-skill/ })).toBeNull()
    await user.clear(combo)
    await user.type(combo, 'new-skill')
    expect(screen.getByRole('option', { name: /new-skill/ })).toBeTruthy()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: /Add an instruction fragment/ }))
    expect(screen.queryByRole('option', { name: /rules/ })).toBeNull()
  })

  it('an own include with no parent include has Remove but no Exclude button', async () => {
    const own = [
      item({
        id: 'own-a1',
        kind: 'skill',
        ref_id: '00000000-0000-0000-0000-0000000000a1',
        ref_slug: 'existing-skill',
        pin: { version: 2 },
      }),
    ]
    itemsMock({ own })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('pinned v 2')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Remove existing-skill' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Exclude existing-skill' })).toBeNull()
    // Adding a skill the parent doesn't include: still no Exclude button on it.
    await user.click(screen.getByRole('button', { name: /Add a skill/ }))
    await user.type(await screen.findByRole('combobox'), 'new-skill')
    await user.keyboard('{Enter}')
    expect(screen.getByRole('button', { name: 'Remove new-skill' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Exclude new-skill' })).toBeNull()
  })

  it('an own include overriding a parent include has Exclude, and pressing it then Save sends exclude for that ref', async () => {
    const refId = '00000000-0000-0000-0000-0000000000a1'
    const parentOwn = item({ id: 'parent-a1', kind: 'skill', ref_id: refId, ref_slug: 'existing-skill', mode: 'include' })
    const override = item({
      id: 'own-a1',
      kind: 'skill',
      ref_id: refId,
      ref_slug: 'existing-skill',
      mode: 'include',
      pin: { version: 2 },
    })
    const mock = itemsMock({ own: [override], parent: [parentOwn], parentSlug: 'base' })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('pinned v 2')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Exclude existing-skill' }))
    await user.click(screen.getByRole('button', { name: 'Save items' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'PUT')).toBe(true))
    const sent = JSON.parse(mock.calls.find((c) => c.method === 'PUT')!.text)
    expect(sent.items).toEqual([{ kind: 'skill', ref_id: refId, mode: 'exclude', pin: { version: 2 }, settings: {} }])
    // It now reads as an excluded inherited item, with Stop excluding.
    expect(await screen.findByRole('button', { name: 'Stop excluding existing-skill' })).toBeTruthy()
  })

  it('an orphan exclude (the parent does not include it) shows Remove and “not inherited from the parent”', async () => {
    const orphan = item({
      id: 'orphan-a1',
      kind: 'skill',
      ref_id: '00000000-0000-0000-0000-0000000000a1',
      ref_slug: 'existing-skill',
      mode: 'exclude',
    })
    itemsMock({ own: [orphan] })
    renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByText('not inherited from the parent')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Remove existing-skill' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Stop excluding existing-skill' })).toBeNull()
  })

  it('on a 409 stale_revision shows the message and Reload, which refetches and drops the draft', async () => {
    let puts = 0
    let serverRevision = 4
    let serverItems: unknown[] = [item({ id: 'item-a', kind: 'skill', ref_id: '00000000-0000-0000-0000-0000000000a1', ref_slug: 'existing-skill' })]
    const mock = mockApi({
      'GET /api/v1/profiles/:slug': () => json({ profile: profile() }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: serverRevision, items: serverItems }),
      'PUT /api/v1/profiles/:slug/items': () => {
        puts++
        // Someone else saved meanwhile: the profile is now at revision 5 with no items.
        serverRevision = 5
        serverItems = []
        return problem(409, 'stale_revision', 'profile "personal" is at revision 5; base_revision 4 is stale')
      },
      'GET /api/v1/skills': () => json({ skills: [skill()] }),
      'GET /api/v1/instructions': () => json({ instructions: [fragment()] }),
    })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    await screen.findByText('existing-skill')
    // Add a fragment to make a draft worth keeping.
    await user.click(await screen.findByRole('button', { name: /Add an instruction fragment/ }))
    await user.type(await screen.findByRole('combobox'), 'House rules')
    await user.keyboard('{Enter}')
    await user.click(screen.getByRole('button', { name: 'Save items' }))
    expect(puts).toBe(1)
    expect(await screen.findByText(/This profile changed while you were editing \(now revision 5\)/)).toBeTruthy()
    // The draft is listed under the message.
    // The unsaved draft is listed under the message.
    const alertText = screen.getAllByRole('alert').map((n) => n.textContent).join(' | ')
    expect(alertText).toContain('instruction fragment rules (include)')
    await user.click(screen.getByRole('button', { name: 'Reload' }))
    expect(await screen.findByText(/Loaded revision 5/)).toBeTruthy()
    expect(screen.queryByText('existing-skill')).toBeNull()
    expect(mock.calls.some((c) => c.method === 'GET' && c.path === '/api/v1/profiles/personal/items')).toBe(true)
  })

  it('after a 409 stale_revision, Save mine on top refetches the new revision and re-sends my draft with it', async () => {
    let serverRevision = 4
    let serverItems: unknown[] = [item({ id: 'item-a', kind: 'skill', ref_id: '00000000-0000-0000-0000-0000000000a1', ref_slug: 'existing-skill' })]
    const puts: Record<string, unknown>[] = []
    mockApi({
      'GET /api/v1/profiles/:slug': () => json({ profile: profile() }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: serverRevision, items: serverItems }),
      'PUT /api/v1/profiles/:slug/items': ({ json: read }) => {
        const body = read()
        puts.push(body)
        if (puts.length === 1) {
          // Someone else saved meanwhile: the profile is now at revision 5 with no items.
          serverRevision = 5
          serverItems = []
          return problem(409, 'stale_revision', 'profile "personal" is at revision 5; base_revision 4 is stale')
        }
        serverRevision = (body.base_revision as number) + 1
        return json({
          revision: serverRevision,
          items: (body.items as Record<string, unknown>[]).map((it, i) => item({ ...it, id: `saved-${i}`, ref_slug: it.ref_slug ?? slugOf(it) })),
        })
      },
      'GET /api/v1/skills': () => json({ skills: [skill()] }),
      'GET /api/v1/instructions': () => json({ instructions: [fragment()] }),
    })
    const { user } = renderApp('/profiles/personal')
    await screen.findByRole('heading', { name: 'Personal' })
    await screen.findByText('existing-skill')
    // Add a fragment to make a draft worth keeping.
    await user.click(await screen.findByRole('button', { name: /Add an instruction fragment/ }))
    await user.type(await screen.findByRole('combobox'), 'House rules')
    await user.keyboard('{Enter}')
    await user.click(screen.getByRole('button', { name: 'Save items' }))
    expect(await screen.findByRole('button', { name: 'Save mine on top' })).toBeTruthy()
    expect(screen.getByText('replaces their changes')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Save mine on top' }))
    await waitFor(() => expect(puts).toHaveLength(2))
    // First save was based on revision 4; the second uses the current revision 5 and carries my whole draft: the
    // existing skill and my new fragment.
    expect(puts[0].base_revision).toBe(4)
    expect(puts[1].base_revision).toBe(5)
    expect((puts[1].items as { ref_id: string; mode: string }[]).map((i) => `${i.ref_id}:${i.mode}`)).toEqual([
      '00000000-0000-0000-0000-0000000000a1:include',
      '00000000-0000-0000-0000-0000000000f1:include',
    ])
    expect(await screen.findByText('Saved, revision 6')).toBeTruthy()
  })
})

describe('profile settings and delete', () => {
  function settingsMock(profiles: unknown[], machines: unknown[], extra: Record<string, Handler> = {}) {
    return mockApi({
      'GET /api/v1/profiles': () => json({ profiles }),
      'GET /api/v1/profiles/:slug': ({ params }) =>
        json({ profile: profiles.find((p: any) => p.slug === params.slug) ?? profiles[0] }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 4, items: [] }),
      'GET /api/v1/machines': () => json({ machines }),
      'GET /api/v1/instructions': () => json({ instructions: [] }),
      'GET /api/v1/skills': () => json({ skills: [] }),
      ...extra,
    })
  }

  it('changing targets sends a PATCH with canonical-order targets and only the changed field', async () => {
    const profiles = [profile({ targets: ['opencode'] })]
    const mock = settingsMock(profiles, [], {
      'PATCH /api/v1/profiles/:slug': ({ json: read }) => json({ profile: profile(read()) }),
    })
    const { user } = renderApp('/profiles/personal?tab=settings')
    await screen.findByLabelText('Name')
    await user.click(screen.getByLabelText('Codex'))
    await user.click(screen.getByLabelText('OpenCode'))
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'PATCH')).toBe(true))
    const patch = JSON.parse(mock.calls.find((c) => c.method === 'PATCH')!.text)
    expect(patch).toEqual({ targets: ['codex'] })
    expect(await screen.findByText('Saved')).toBeTruthy()
  })

  it('delete on 409 profile_in_use names the active machines and links to /machines', async () => {
    const profiles = [profile()]
    settingsMock(profiles, [machine({ label: 'Laptop', profile: 'personal' })], {
      'DELETE /api/v1/profiles/:slug': () => problem(409, 'profile_in_use', 'machines are on this profile; move them to another profile or revoke them first'),
    })
    const { user } = renderApp('/profiles/personal?tab=settings')
    await user.click(await screen.findByRole('button', { name: /Delete profile/ }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText('Machines are still on this profile. Move them to another profile first.')).toBeTruthy()
    expect(await screen.findByText('Laptop')).toBeTruthy()
    const link = screen.getByRole('link', { name: /Go to Machines/ })
    expect(link.getAttribute('href')).toBe('/machines')
  })

  it('delete on 409 has_children names the children', async () => {
    const profiles = [profile(), profile({ slug: 'child', name: 'Child', parent: 'personal' })]
    settingsMock(profiles, [], {
      'DELETE /api/v1/profiles/:slug': () => problem(409, 'has_children', 'this profile has child profiles'),
    })
    const { user } = renderApp('/profiles/personal?tab=settings')
    await user.click(await screen.findByRole('button', { name: /Delete profile/ }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText(/Other profiles inherit from this one: Child\./)).toBeTruthy()
  })

  it('deletes and navigates to /profiles, announcing Deleted', async () => {
    const profiles = [profile()]
    const mock = settingsMock(profiles, [], {
      'DELETE /api/v1/profiles/:slug': () => new Response(null, { status: 204 }),
    })
    const { user, router } = renderApp('/profiles/personal?tab=settings')
    await user.click(await screen.findByRole('button', { name: /Delete profile/ }))
    const confirm = await screen.findByRole('alertdialog')
    await user.click(within(confirm).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(mock.calls.some((c) => c.method === 'DELETE')).toBe(true))
    await waitFor(() => expect(router.state.location.pathname).toBe('/profiles'))
    expect(await screen.findByText('Deleted')).toBeTruthy()
    expect(screen.getByRole('status').textContent).toBe('Deleted')
  })
})

describe('profile manifest', () => {
  it('shows skills and names each target’s fragments by body hash, with an unknown fragment fallback', async () => {
    const manifest = {
      revision: 4,
      profile: 'personal',
      targets: ['claude-code', 'codex'],
      skills: [{ id: 'example-skill', origin: 'own', version: 2, tree: H('7') }],
      instructions: {
        'claude-code': [H('a'), H('c'), H('e')],
        codex: [H('a')],
      },
      mcp: [],
      secrets: [],
    }
    mockApi({
      'GET /api/v1/profiles/:slug': () => json({ profile: profile() }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 4, items: [] }),
      'GET /api/v1/profiles/:slug/manifest': () => json(manifest),
      'GET /api/v1/profiles/:slug/instructions/:target': ({ params }) =>
        json({
          profile: 'personal',
          target: params.target,
          revision: 4,
          content: 'Be kind.\n',
          sha256: H('9'),
        }),
      'GET /api/v1/instructions': () =>
        json({
          instructions: [
            fragment({ slug: 'rules', title: 'House rules', body_sha256: H('a'), current_version: 3 }),
          ],
        }),
    })
    renderApp('/profiles/personal?tab=manifest')
    await screen.findByRole('heading', { name: 'Personal' })
    expect(await screen.findByRole('link', { name: 'example-skill' })).toBeTruthy()
    expect(await screen.findByText('In render order.')).toBeTruthy()
    // House rules appears for Claude Code and Codex (its current hash), with slug and version.
    const rules = screen.getAllByRole('link', { name: 'House rules' })
    expect(rules.length).toBe(2)
    expect(rules[0].getAttribute('href')).toBe('/instructions/rules?tab=preview')
    expect(screen.getAllByText('rules').length).toBeGreaterThanOrEqual(2)
    expect(screen.getAllByText('v3').length).toBeGreaterThanOrEqual(2)
    // The two other hashes in claude-code are unknown.
    expect(screen.getByText(`unknown fragment, sha256:${'c'.repeat(12)}…`)).toBeTruthy()
    expect(screen.getByText(`unknown fragment, sha256:${'e'.repeat(12)}…`)).toBeTruthy()
    // Claude Code has 3 fragments (1 named, 2 unknown) and Codex has 1.
    const headings = screen.getAllByRole('heading', { level: 3 }).map((h) => h.textContent)
    expect(headings).toContain('Claude Code · 3 fragments')
    expect(headings).toContain('Codex · 1 fragments')
  })

  it('names a pinned old version’s body by loading that fragment’s versions', async () => {
    const pinned = item({
      id: 'pinned',
      kind: 'instruction_fragment',
      ref_id: '00000000-0000-0000-0000-0000000000f1',
      ref_slug: 'rules',
      mode: 'include',
      pin: { version: 1 },
    })
    const manifest = {
      revision: 4,
      profile: 'personal',
      targets: ['codex'],
      skills: [],
      instructions: { codex: [H('d')] },
      mcp: [],
      secrets: [],
    }
    mockApi({
      'GET /api/v1/profiles/:slug': () => json({ profile: profile() }),
      'GET /api/v1/profiles/:slug/items': () => json({ revision: 4, items: [pinned] }),
      'GET /api/v1/profiles/:slug/manifest': () => json(manifest),
      'GET /api/v1/profiles/:slug/instructions/:target': () =>
        json({ profile: 'personal', target: 'codex', revision: 4, content: '', sha256: H('9') }),
      'GET /api/v1/instructions': () =>
        json({
          instructions: [fragment({ slug: 'rules', title: 'House rules', body_sha256: H('a'), current_version: 3 })],
        }),
      'GET /api/v1/instructions/:slug/versions': () =>
        json({
          versions: [
            { id: 'v3', version: 3, body_sha256: H('a'), message: '', created_at: '2026-01-03T00:00:00Z' },
            { id: 'v1', version: 1, body_sha256: H('d'), message: '', created_at: '2026-01-01T00:00:00Z' },
          ],
        }),
    })
    renderApp('/profiles/personal?tab=manifest')
    const link = await screen.findByRole('link', { name: 'House rules' })
    expect(link.getAttribute('href')).toBe('/instructions/rules?tab=preview')
    // It's named as the pinned version 1, not the current version 3.
    const target = link.closest('li')!
    expect(within(target).getByText('v1')).toBeTruthy()
  })
})
