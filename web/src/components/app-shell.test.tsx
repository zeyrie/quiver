import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { json, mockApi } from '@/test/fetch'
import { renderApp } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

function fragment() {
  return {
    id: '00000000-0000-0000-0000-0000000000f1',
    slug: 'house-rules',
    title: 'House rules',
    targets: null,
    position: 0,
    current_version: 2,
    size: 10,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function shellMock() {
  return mockApi({
    'GET /api/v1/skills': () => json({ skills: [] }),
    'GET /api/v1/profiles': () => json({ profiles: [] }),
    'GET /api/v1/instructions': () => json({ instructions: [fragment()] }),
    'GET /api/v1/instructions/:slug': () =>
      json({
        instruction: fragment(),
        current: {
          id: '00000000-0000-0000-0000-0000000000v2',
          version: 2,
          body_sha256: `sha256:${'a'.repeat(64)}`,
          message: '',
          created_at: '2026-01-01T00:00:00Z',
        },
        body: 'Be kind.',
      }),
  })
}

describe('AppShell', () => {
  it('has the five sidebar links in order and marks the active one', async () => {
    shellMock()
    renderApp('/instructions')
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    const links = within(nav).getAllByRole('link')
    expect(links.map((l) => l.textContent)).toEqual(['Instructions', 'Skills', 'Profiles', 'Machines', 'Sessions'])
    expect(within(nav).getByRole('link', { name: 'Instructions' }).getAttribute('aria-current')).toBe('page')
    expect(within(nav).getByRole('link', { name: 'Machines' }).getAttribute('aria-current')).toBeNull()
  })

  it('opens the palette with Ctrl+K and navigates to a fragment picked by title', async () => {
    shellMock()
    const { user, router } = renderApp('/machines')
    await screen.findByRole('heading', { name: 'Machines' })
    await user.keyboard('{Control>}k{Control/}')
    const combo = await screen.findByRole('combobox')
    await user.type(combo, 'House rules')
    await user.keyboard('{Enter}')
    await waitFor(() => expect(router.state.location.pathname).toBe('/instructions/house-rules'))
    await waitFor(() => expect(screen.queryByRole('combobox')).toBeNull())
  })

  it('opening the palette adds no <style> element (Radix scroll lock uses an adopted stylesheet under the CSP)', async () => {
    shellMock()
    const initial = [...document.adoptedStyleSheets]
    const stylesBefore = document.head.querySelectorAll('style').length
    const { user } = renderApp('/machines')
    await screen.findByRole('heading', { name: 'Machines' })
    await user.keyboard('{Control>}k{Control/}')
    await screen.findByRole('combobox')
    // No <style> was injected (the CSP would block it); the lock's rules came as an adopted stylesheet.
    expect(document.head.querySelectorAll('style').length).toBe(stylesBefore)
    const adopted = document.adoptedStyleSheets.filter((s) => !initial.includes(s))
    expect(adopted.length).toBeGreaterThanOrEqual(1)
    expect(adopted.some((s) => Array.from(s.cssRules).some((r) => r.cssText.includes('data-scroll-locked')))).toBe(true)
    await user.keyboard('{Escape}')
    await waitFor(() => expect(document.adoptedStyleSheets.filter((s) => !initial.includes(s))).toHaveLength(0))
  })

  it('has a skip link and a main area', async () => {
    shellMock()
    renderApp('/machines')
    expect(await screen.findByRole('link', { name: 'Skip to content' })).toBeTruthy()
    expect(document.getElementById('main')).toBeTruthy()
  })
})
