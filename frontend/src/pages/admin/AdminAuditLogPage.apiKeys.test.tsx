import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  getAuditLog: vi.fn(),
}))

vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    getAuditLog: mocks.getAuditLog,
  }
})

import AdminAuditLogPage from './AdminAuditLogPage'

describe('AdminAuditLogPage API key events', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.getAuditLog.mockResolvedValue({
      entries: [
        {
          id: 1,
          user_id: 'u1',
          username: 'alice',
          event_type: 'api_key_created',
          ip_address: '192.0.2.1',
          user_agent: 'test',
          details: { key_prefix: 'ska_aaaaaaaa' },
          created_at: '2026-12-02T10:00:00Z',
        },
        {
          id: 2,
          user_id: 'u1',
          username: 'alice',
          event_type: 'api_key_revoked',
          ip_address: '192.0.2.1',
          user_agent: 'test',
          details: { key_prefix: 'ska_aaaaaaaa' },
          created_at: '2026-12-02T10:01:00Z',
        },
        {
          id: 3,
          user_id: 'admin',
          username: 'admin',
          event_type: 'admin_revoke_api_key',
          ip_address: '192.0.2.2',
          user_agent: 'test',
          details: { target_user_id: 'u1' },
          created_at: '2026-12-02T10:02:00Z',
        },
        {
          id: 4,
          user_id: 'admin',
          username: 'admin',
          event_type: 'admin_revoke_all_api_keys',
          ip_address: '192.0.2.2',
          user_agent: 'test',
          details: { target_user_id: 'u1', revoked_count: '2' },
          created_at: '2026-12-02T10:03:00Z',
        },
      ],
      total: 4,
      limit: 50,
      offset: 0,
    })
  })

  it('renders translated badges for all four API-key audit events', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <I18nProvider>
        <QueryClientProvider client={qc}>
          <MemoryRouter>
            <AdminAuditLogPage />
          </MemoryRouter>
        </QueryClientProvider>
      </I18nProvider>,
    )

    await waitFor(() => {
      expect(screen.getAllByText('API key created')).toHaveLength(2) // filter option + badge
    })
    expect(screen.getAllByText('API key revoked')).toHaveLength(2)
    expect(screen.getAllByText('Admin: API key revoked')).toHaveLength(2)
    expect(screen.getAllByText('Admin: All API keys revoked')).toHaveLength(2)
  })
})
