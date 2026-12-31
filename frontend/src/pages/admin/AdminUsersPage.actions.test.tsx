import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AdminUser } from '@/api/auth'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import AdminUsersPage from './AdminUsersPage'

const mocks = vi.hoisted(() => ({
  getAdminUsers: vi.fn(),
  getAuthConfig: vi.fn(),
  adminCreateUser: vi.fn(),
  adminResetPassword: vi.fn(),
  getAdminUserSessions: vi.fn(),
  adminRevokeUserSessions: vi.fn(),
  adminDeleteUser: vi.fn(),
  adminDeactivateUser: vi.fn(),
  adminSetUserAdmin: vi.fn(),
  getAdminUserLibraryDir: vi.fn(),
  adminSetUserLibraryDir: vi.fn(),
  adminRenameUser: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

vi.mock('@/api/auth', async () => ({
  ...(await vi.importActual<typeof import('@/api/auth')>('@/api/auth')),
  getAdminUsers: mocks.getAdminUsers,
  getAuthConfig: mocks.getAuthConfig,
  adminCreateUser: mocks.adminCreateUser,
  adminResetPassword: mocks.adminResetPassword,
  getAdminUserSessions: mocks.getAdminUserSessions,
  adminRevokeUserSessions: mocks.adminRevokeUserSessions,
  adminDeleteUser: mocks.adminDeleteUser,
  adminDeactivateUser: mocks.adminDeactivateUser,
  adminSetUserAdmin: mocks.adminSetUserAdmin,
  getMe: vi.fn(async () => ({ user_id: 'admin-1', username: 'admin', is_admin: true })),
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: vi.fn(async () => ({ hotfolder: { mode: { value: 'disabled' } } })),
}))

vi.mock('@/api/shadowfs', async () => ({
  ...(await vi.importActual<typeof import('@/api/shadowfs')>('@/api/shadowfs')),
  getAdminUserLibraryDir: mocks.getAdminUserLibraryDir,
  adminSetUserLibraryDir: mocks.adminSetUserLibraryDir,
  adminRenameUser: mocks.adminRenameUser,
}))

const otherUser: AdminUser = {
  id: 'user-2',
  username: 'mock-user',
  display_name: '',
  email: 'mock-user@example.test',
  is_admin: false,
  is_active: true,
  email_verified: true,
  registration_source: 'email',
  last_login_at: null,
  created_at: '2026-01-01T00:00:00Z',
  deleted_at: null,
  hotfolder_enabled: false,
  pending_approval: false,
}

function renderPage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <I18nProvider>
      <QueryClientProvider client={client}>
        <AdminUsersPage />
      </QueryClientProvider>
    </I18nProvider>,
  )
}

async function openUserMenu() {
  const row = await screen.findByRole('row', { name: /^mock-user / })
  await userEvent.click(within(row).getByTitle('Actions'))
}

describe('AdminUsersPage actions', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.getAdminUsers.mockResolvedValue({ users: [otherUser], total: 1, limit: 50, offset: 0 })
    mocks.getAuthConfig.mockResolvedValue({ smtp_configured: true })
    mocks.adminCreateUser.mockResolvedValue({ invite_sent: true })
    mocks.adminResetPassword.mockResolvedValue({ status: 'ok' })
    mocks.getAdminUserSessions.mockResolvedValue({
      sessions: [
        {
          family_id: 'session-family-1',
          user_agent: 'Test Browser',
          ip_address: '198.51.100.10',
          created_at: '2026-01-01T00:00:00Z',
          expires_at: '2099-01-01T00:00:00Z',
          revoked: false,
        },
      ],
    })
    mocks.adminRevokeUserSessions.mockResolvedValue({ status: 'ok' })
    mocks.adminDeleteUser.mockResolvedValue({ status: 'ok' })
    mocks.adminDeactivateUser.mockResolvedValue({ status: 'ok' })
    mocks.getAdminUserLibraryDir.mockResolvedValue({
      user_id: otherUser.id,
      library_dir_name: 'example',
      effective_name: 'example',
    })
    mocks.adminSetUserLibraryDir.mockResolvedValue({ status: 'ok' })
    mocks.adminRenameUser.mockResolvedValue({ status: 'ok' })
  })

  it.each([
    ['de', 'Seite 1', 'Seite 2'],
    ['en', 'Page 1', 'Page 2'],
    ['fr', 'Page 1', 'Page 2'],
    ['it', 'Pagina 1', 'Pagina 2'],
    ['es', 'Página 1', 'Página 2'],
  ])('interpolates the current page in %s while navigating', async (language, firstPage, lastPage) => {
    await i18n.changeLanguage(language)
    mocks.getAdminUsers.mockImplementation(async ({ offset }: { offset: number }) => ({
      users: [otherUser],
      total: 55,
      limit: 50,
      offset,
    }))
    renderPage()
    await screen.findByRole('row', { name: /^mock-user / })
    expect(screen.getByText(firstPage)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: i18n.t('common.back') })).toBeDisabled()

    await userEvent.click(screen.getByRole('button', { name: i18n.t('common.next') }))
    await waitFor(() => expect(mocks.getAdminUsers).toHaveBeenLastCalledWith(expect.objectContaining({ offset: 50 })))
    expect(await screen.findByText(lastPage)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: i18n.t('common.next') })).toBeDisabled()

    await userEvent.click(screen.getByRole('button', { name: i18n.t('common.back') }))
    expect(await screen.findByText(firstPage)).toBeInTheDocument()
  })

  it('shows a numeric first page when no users match', async () => {
    mocks.getAdminUsers.mockResolvedValue({ users: [], total: 0, limit: 50, offset: 0 })
    renderPage()
    await screen.findByText('No users found.')
    expect(screen.getByText('Page 1')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Back' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
  })

  it('creates a user by invitation without a password', async () => {
    renderPage()
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }))
    const dialog = within(screen.getByRole('dialog'))
    await userEvent.type(dialog.getByPlaceholderText('user@example.com'), 'invite@example.test')
    await userEvent.type(dialog.getByPlaceholderText('username'), 'invite-user')
    await userEvent.click(dialog.getByRole('button', { name: 'Create user' }))
    await waitFor(() => {
      expect(mocks.adminCreateUser).toHaveBeenCalledWith({
        email: 'invite@example.test',
        username: 'invite-user',
        password: undefined,
      })
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
  })

  it('resets the selected user by email instead of passing a password', async () => {
    renderPage()
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Reset password' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByRole('button', { name: 'Reset' })).toBeDisabled()
    await userEvent.click(dialog.getByRole('radio', { name: 'Send reset link by email' }))
    await userEvent.click(dialog.getByRole('button', { name: 'Reset' }))
    await waitFor(() => {
      expect(mocks.adminResetPassword).toHaveBeenCalledWith(otherUser.id, {
        password: undefined,
        send_email: true,
      })
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
  })

  it('loads and revokes sessions for the selected user', async () => {
    renderPage()
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Show sessions' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(await dialog.findByText('198.51.100.10')).toBeInTheDocument()
    expect(mocks.getAdminUserSessions).toHaveBeenCalledWith(otherUser.id)
    await userEvent.click(dialog.getByRole('button', { name: 'Revoke all active sessions' }))
    await waitFor(() => expect(mocks.adminRevokeUserSessions).toHaveBeenCalledWith(otherUser.id))
  })

  it('requires the selected username before deleting and retains the original API target', async () => {
    renderPage()
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Delete' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.queryByRole('button', { name: 'Delete permanently' })).not.toBeInTheDocument()
    await userEvent.click(dialog.getByRole('button', { name: 'Next' }))
    const confirm = dialog.getByRole('button', { name: 'Delete permanently' })
    expect(confirm).toBeDisabled()
    const input = dialog.getByPlaceholderText(otherUser.username)
    await userEvent.type(input, 'another-user')
    expect(confirm).toBeDisabled()
    await userEvent.clear(input)
    await userEvent.type(input, ' MOCK-USER ')
    expect(confirm).toBeEnabled()
    await userEvent.click(confirm)
    await waitFor(() => expect(mocks.adminDeleteUser).toHaveBeenCalledWith(otherUser.id, otherUser.username))
  })

  it('clears a library directory override with null without starting a rename', async () => {
    renderPage()
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Edit library dir' }))
    const dialog = within(screen.getByRole('dialog'))
    const input = await dialog.findByDisplayValue('example')
    expect(mocks.getAdminUserLibraryDir).toHaveBeenCalledWith(otherUser.id)
    await userEvent.clear(input)
    await userEvent.click(dialog.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(mocks.adminSetUserLibraryDir).toHaveBeenCalledWith(otherUser.id, null))
    expect(mocks.adminRenameUser).not.toHaveBeenCalled()
  })

  it('keeps self-demotion disabled and applies a confirmed action to the selected user', async () => {
    mocks.getAdminUsers.mockResolvedValue({
      users: [otherUser, { ...otherUser, id: 'admin-1', username: 'self-admin', is_admin: true }],
      total: 2,
      limit: 50,
      offset: 0,
    })
    renderPage()
    const self = await screen.findByRole('row', { name: /self-admin/ })
    await userEvent.click(within(self).getByTitle('Actions'))
    expect(screen.getByRole('menuitem', { name: 'Demote from admin' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.queryByRole('menuitem', { name: 'Delete' })).not.toBeInTheDocument()
    expect(mocks.adminSetUserAdmin).not.toHaveBeenCalled()
    await userEvent.keyboard('{Escape}')
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Deactivate' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('mock-user can no longer sign in afterwards.')).toBeInTheDocument()
    expect(mocks.adminDeactivateUser).not.toHaveBeenCalled()
    await userEvent.click(dialog.getByRole('button', { name: 'Deactivate' }))
    await waitFor(() => expect(mocks.adminDeactivateUser.mock.calls[0]?.[0]).toBe(otherUser.id))
  })

  it.each([
    ['email', 'Email registration'],
    ['admin_invite', 'Invitation'],
    ['google', 'Google'],
  ])('names the registration source %s', async (source, label) => {
    mocks.getAdminUsers.mockResolvedValue({
      users: [{ ...otherUser, registration_source: source }],
      total: 1,
      limit: 50,
      offset: 0,
    })
    renderPage()
    const row = await screen.findByRole('row', { name: /^mock-user / })
    expect(within(row).getByText(label)).toBeInTheDocument()
  })

  it('reports a finished promotion as done, not as a command', async () => {
    mocks.adminSetUserAdmin.mockResolvedValue({ status: 'ok' })
    renderPage()
    await openUserMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Promote to admin' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Promote to admin' }))
    await waitFor(() => expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: 'Promoted to admin' }))
  })

  it('resets the page offset on a filter change before refetching', async () => {
    mocks.getAdminUsers.mockResolvedValue({ users: [otherUser], total: 55, limit: 50, offset: 0 })
    renderPage()
    expect(await screen.findByText(otherUser.username)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Next' }))
    await waitFor(() =>
      expect(mocks.getAdminUsers).toHaveBeenLastCalledWith({
        search: undefined,
        status: 'active',
        limit: 50,
        offset: 50,
      }),
    )
    await userEvent.selectOptions(screen.getByRole('combobox'), 'pending')
    await waitFor(() =>
      expect(mocks.getAdminUsers).toHaveBeenLastCalledWith({
        search: undefined,
        status: 'pending',
        limit: 50,
        offset: 0,
      }),
    )
  })
})
