import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { json, mockApi } from '@/test/fetch'
import { renderApp } from '@/test/render'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('device approval page with no profiles', () => {
  it('shows the message and a link to /profiles that opens in a new tab', async () => {
    mockApi({
      'GET /api/v1/profiles': () => json({ profiles: [] }),
      'POST /api/v1/enrollments/claim': () =>
        json({
          enrollment: {
            id: '00000000-0000-0000-0000-0000000000e1',
            user_code: 'KXQM-BTRD',
            hostname: 'laptop.local',
            platform: 'darwin/arm64',
            fingerprint: 'KQ7M-D2XR-9TBF-4WNA',
            requested_label: '',
            requested_profile: '',
            status: 'pending',
            ip: null,
            expires_at: '2026-01-01T00:10:00Z',
            created_at: '2026-01-01T00:00:00Z',
            decided_at: null,
            machine_id: null,
          },
        }),
    })
    renderApp('/auth/device?code=KXQM-BTRD')
    expect(
      await screen.findByText(/You have no profiles yet\./, { exact: false }),
    ).toBeTruthy()
    expect(screen.getByText(/then come back to this tab to approve this machine/)).toBeTruthy()
    const link = screen.getByRole('link', { name: 'Create a profile' })
    expect(link.getAttribute('href')).toBe('/profiles')
    expect(link.getAttribute('target')).toBe('_blank')
    expect(link.getAttribute('rel')).toBe('noopener noreferrer')
  })
})
