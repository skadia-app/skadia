import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  getAdminUsers: vi.fn(),
  getAdminUserAPIKeys: vi.fn(),
  adminRevokeUserAPIKey: vi.fn(),
  adminRevokeAllUserAPIKeys: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: vi.fn(async () => ({ hotfolder: { mode: { value: 'disabled' } } })),
}))

vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    getAdminUsers: mocks.getAdminUsers,
    getAdminUserAPIKeys: mocks.getAdminUserAPIKeys,
    adminRevokeUserAPIKey: mocks.adminRevokeUserAPIKey,
    adminRevokeAllUserAPIKeys: mocks.adminRevokeAllUserAPIKeys,
    getMe: vi.fn(async () => ({ user_id: 'admin-1', username: 'admin', is_admin: true })),
  }
})

import AdminUsersPage from './AdminUsersPage'

function renderPage() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <I18nProvider>
      <QueryClientProvider client={qc}>
        <AdminUsersPage />
      </QueryClientProvider>
    </I18nProvider>,
  )
}

describe('AdminUsersPage API keys management', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.getAdminUsers.mockResolvedValue({
      users: [
        {
          id: 'user-2',
          username: 'alice',
          display_name: 'Alice',
          email: 'alice@example.test',
          is_admin: false,
          is_active: true,
          email_verified: true,
          registration_source: 'registration',
          last_login_at: null,
          created_at: '2026-12-01T00:00:00Z',
          deleted_at: null,
          hotfolder_enabled: false,
          pending_approval: false,
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
    })
    mocks.getAdminUserAPIKeys.mockResolvedValue({
      api_keys: [
        {
          id: 'key-10',
          name: 'Watch Uploader',
          key_prefix: 'ska_99887766',
          scopes: ['activities:upload'],
          status: 'active',
          created_at: '2026-12-01T00:00:00Z',
          expires_at: null,
          revoked_at: null,
          last_used_at: '2026-12-02T08:00:00Z',
          last_used_ip: '198.51.100.5',
        },
      ],
      total: 1,
      active_count: 1,
      limit: 50,
      offset: 0,
    })
    mocks.adminRevokeUserAPIKey.mockResolvedValue({ status: 'api_key_revoked' })
    mocks.adminRevokeAllUserAPIKeys.mockResolvedValue({ status: 'api_keys_revoked', revoked_count: 1 })
  })

  it('opens user API keys dialog, requires confirmation before revoking, and paginates beyond 50 keys', async () => {
    mocks.getAdminUserAPIKeys
      .mockResolvedValueOnce({
        api_keys: [
          {
            id: 'key-10',
            name: 'Watch Uploader',
            key_prefix: 'ska_99887766',
            scopes: ['activities:upload'],
            status: 'active',
            created_at: '2026-12-01T00:00:00Z',
            expires_at: null,
            revoked_at: null,
            last_used_at: '2026-12-02T08:00:00Z',
            last_used_ip: '198.51.100.5',
          },
        ],
        total: 55,
        active_count: 2,
        limit: 50,
        offset: 0,
      })
      .mockResolvedValue({
        api_keys: [
          {
            id: 'key-55',
            name: 'Legacy Sync',
            key_prefix: 'ska_11223344',
            scopes: ['activities:read'],
            status: 'active',
            created_at: '2025-01-01T00:00:00Z',
            expires_at: null,
            revoked_at: null,
            last_used_at: null,
            last_used_ip: null,
          },
        ],
        total: 55,
        active_count: 2,
        limit: 50,
        offset: 50,
      })

    renderPage()

    expect(await screen.findByText('alice')).toBeInTheDocument()

    // Open row actions menu.
    await userEvent.click(screen.getByTitle('Actions'))
    await userEvent.click(await screen.findByText('Show API keys'))

    expect(await screen.findByText('API Keys — alice')).toBeInTheDocument()
    expect(await screen.findByText('Watch Uploader')).toBeInTheDocument()
    expect(within(screen.getByRole('dialog')).getByText('Page 1')).toBeInTheDocument()
    expect(screen.getByText('198.51.100.5')).toBeInTheDocument()

    // Revoke single key requires confirmation first.
    await userEvent.click(screen.getByRole('button', { name: 'Revoke' }))
    expect(mocks.adminRevokeUserAPIKey).not.toHaveBeenCalled()
    const confirmSingleBtns = screen.getAllByRole('button', { name: 'Revoke' })
    await userEvent.click(confirmSingleBtns[confirmSingleBtns.length - 1])
    await waitFor(() => {
      expect(mocks.adminRevokeUserAPIKey).toHaveBeenCalledWith('user-2', 'key-10')
    })

    // Navigate to next page inside the API keys dialog.
    const nextButtons = screen.getAllByRole('button', { name: 'Next' })
    await userEvent.click(nextButtons[nextButtons.length - 1])
    expect(await screen.findByText('Legacy Sync')).toBeInTheDocument()
    expect(within(screen.getByRole('dialog')).getByText('Page 2')).toBeInTheDocument()

    // Revoke all keys button inside dialog requires confirmation first.
    await userEvent.click(screen.getByRole('button', { name: 'Revoke all API keys' }))
    expect(mocks.adminRevokeAllUserAPIKeys).not.toHaveBeenCalled()
    const confirmAllBtns = screen.getAllByRole('button', { name: 'Revoke all API keys' })
    await userEvent.click(confirmAllBtns[confirmAllBtns.length - 1])
    await waitFor(() => {
      expect(mocks.adminRevokeAllUserAPIKeys).toHaveBeenCalledWith('user-2')
    })
  })
})
