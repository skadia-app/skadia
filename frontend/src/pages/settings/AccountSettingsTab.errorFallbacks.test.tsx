import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { addToastMock, updateMeMock, changeEmailMock, changePasswordMock, getSessionsMock, revokeSessionMock, account } =
  vi.hoisted(() => ({
    addToastMock: vi.fn(),
    updateMeMock: vi.fn(),
    changeEmailMock: vi.fn(),
    changePasswordMock: vi.fn(),
    getSessionsMock: vi.fn().mockResolvedValue({ sessions: [] }),
    revokeSessionMock: vi.fn(),
    account: { hasPassword: true, mustChangePassword: false },
  }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({
    user: {
      username: 'test',
      display_name: 'Test User',
      email: 'test@example.com',
      has_password: account.hasPassword,
    },
    ...account,
  }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: addToastMock }),
}))

vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    updateMe: updateMeMock,
    changeEmail: changeEmailMock,
    changePassword: changePasswordMock,
    getSessions: getSessionsMock,
    revokeSession: revokeSessionMock,
    getMyAPIKeys: vi.fn().mockResolvedValue({
      api_keys_enabled: true,
      api_keys: [],
      max_active_keys: 25,
      active_count: 0,
      available_scopes: [],
    }),
    getLatestDataExport: vi.fn().mockResolvedValue(null),
  }
})

import AccountSettingsTab from './AccountSettingsTab'

function renderAccountSettings() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AccountSettingsTab />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

describe('AccountSettingsTab error fallbacks', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    account.hasPassword = true
    account.mustChangePassword = false
  })

  it('maps an unmapped profile save error to the generic auth message', async () => {
    updateMeMock.mockRejectedValue(new Error('Update failed'))

    renderAccountSettings()

    const displayNameInput = screen.getByDisplayValue('Test User')
    await userEvent.clear(displayNameInput)
    await userEvent.type(displayNameInput, 'Neuer Name')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(addToastMock).toHaveBeenCalledWith({
        type: 'error',
        title: 'Ein interner Fehler ist aufgetreten.',
        duration: 0,
      })
    })
  })
})

describe('AccountSettingsTab credential guards', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    account.hasPassword = true
    account.mustChangePassword = false
    changeEmailMock.mockResolvedValue({ status: 'verification_email_sent' })
  })

  it('only asks for and submits the current password for password-backed email changes', async () => {
    renderAccountSettings()

    await userEvent.click(screen.getByRole('button', { name: 'E-Mail ändern' }))
    const dialog = screen.getByRole('dialog')
    await userEvent.type(dialog.querySelector('input[type="email"]') as HTMLInputElement, 'new@example.com')
    const password = dialog.querySelector('input[type="password"]') as HTMLInputElement
    expect(password).toBeRequired()
    await userEvent.type(password, 'current-password')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Ändern' }))

    await waitFor(() => {
      expect(changeEmailMock).toHaveBeenCalledWith(
        { new_email: 'new@example.com', password: 'current-password' },
        expect.anything(),
      )
    })
  })

  it('allows OAuth-only users to change email without sending a password', async () => {
    account.hasPassword = false
    renderAccountSettings()

    expect(screen.getByText(/Kein Passwort gesetzt/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Passwort ändern' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'E-Mail ändern' }))
    const dialog = screen.getByRole('dialog')
    expect(dialog.querySelector('input[type="password"]')).toBeNull()
    await userEvent.type(dialog.querySelector('input[type="email"]') as HTMLInputElement, 'new@example.com')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Ändern' }))

    await waitFor(() => {
      expect(changeEmailMock).toHaveBeenCalledWith({ new_email: 'new@example.com' }, expect.anything())
    })
  })

  it('does not submit a forced first password if the confirmation differs', async () => {
    account.hasPassword = false
    account.mustChangePassword = true
    renderAccountSettings()

    const section = screen.getByRole('heading', { name: 'Passwort' }).closest('section') as HTMLElement
    expect(within(section).getByText('Bitte setze ein Passwort für dein Konto.')).toBeInTheDocument()
    expect(section.querySelector('input[autocomplete="current-password"]')).toBeNull()
    const inputs = section.querySelectorAll('input[type="password"]')
    await userEvent.type(inputs[0], 'synthetic-password')
    await userEvent.type(inputs[1], 'different-password')
    await userEvent.click(within(section).getByRole('button', { name: 'Passwort ändern' }))

    expect(changePasswordMock).not.toHaveBeenCalled()
    expect(addToastMock).toHaveBeenCalledWith({
      type: 'error',
      title: 'Passwörter stimmen nicht überein',
      duration: 0,
    })
  })
})

describe('AccountSettingsTab session guards', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    account.hasPassword = true
    account.mustChangePassword = false
    getSessionsMock.mockResolvedValue({
      sessions: [
        { family_id: 'current', ip_address: '192.0.2.1', is_current: true },
        { family_id: 'other-1', ip_address: '192.0.2.2', is_current: false },
        { family_id: 'other-2', ip_address: '192.0.2.3', is_current: false },
      ].map(session => ({
        ...session,
        user_agent: '',
        created_at: '2026-01-01T00:00:00Z',
        expires_at: '2026-02-01T00:00:00Z',
      })),
    })
    revokeSessionMock.mockResolvedValue({ status: 'revoked' })
  })

  it('only revokes the chosen session after confirmation', async () => {
    renderAccountSettings()

    const currentRow = (await screen.findByText('192.0.2.1')).closest('tr') as HTMLElement
    const otherRow = screen.getByText('192.0.2.2').closest('tr') as HTMLElement
    expect(within(currentRow).queryByRole('button', { name: 'Beenden' })).not.toBeInTheDocument()
    await userEvent.click(within(otherRow).getByRole('button', { name: 'Beenden' }))
    const dialog = screen.getByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Session beenden' }))

    await waitFor(() => {
      expect(revokeSessionMock.mock.calls).toEqual([['other-1']])
    })
  })

  it('excludes the current session from bulk revocation and reports a partial failure', async () => {
    revokeSessionMock.mockRejectedValueOnce(new Error('synthetic test failure'))
    renderAccountSettings()

    await userEvent.click(await screen.findByRole('button', { name: 'Alle anderen Sessions beenden' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Alle beenden' }))

    await waitFor(() => {
      expect(revokeSessionMock.mock.calls).toEqual([['other-1'], ['other-2']])
      expect(addToastMock).toHaveBeenCalledWith({
        type: 'warning',
        title: '1 von 2 Sessions beendet',
        duration: 0,
      })
    })
  })
})
