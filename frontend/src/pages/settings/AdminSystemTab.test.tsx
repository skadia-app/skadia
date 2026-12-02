import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminSystemTab from './AdminSystemTab'

const mocks = vi.hoisted(() => ({
  getAdminSettings: vi.fn(),
  putAdminSettings: vi.fn(),
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: mocks.getAdminSettings,
  getEmailTemplates: vi.fn(async () => [
    {
      key: 'future_template',
      subject: 'Subject',
      html: '<p>Body</p>',
      text: 'Body',
      enabled: true,
      source: 'default',
    },
  ]),
  previewEmailTemplate: vi.fn(),
  putAdminSettings: mocks.putAdminSettings,
  resetEmailTemplate: vi.fn(),
  saveEmailTemplate: vi.fn(),
  sendEmailTemplateTest: vi.fn(),
  sendTestEmail: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('AdminSystemTab', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.getAdminSettings.mockResolvedValue({
      smtp: {
        host: { value: '', source: 'default' },
        port: { value: '587', source: 'default' },
        username: { value: '', source: 'default' },
        password: { value: '', source: 'default', has_value: false },
        from: { value: '', source: 'default' },
        tls: { value: 'starttls', source: 'default' },
      },
      registration: {
        mode: { value: 'invite', source: 'default' },
      },
      app: {
        name: { value: 'Skadia', source: 'default' },
        url: { value: 'http://localhost:5173', source: 'default' },
      },
      auth: {
        api_keys_enabled: { value: 'true', source: 'default' },
      },
    })
    mocks.putAdminSettings.mockResolvedValue({})
  })

  it('uses an unknown label for unrecognized email template keys', async () => {
    render(<AdminSystemTab />, { wrapper })

    expect(await screen.findByText('Unbekannte Vorlage')).toBeInTheDocument()
    expect(screen.queryByText('future_template')).not.toBeInTheDocument()
  })

  it('omits env-locked auth.api_keys_enabled when saving sibling registration/app settings', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      smtp: {
        host: { value: '', source: 'default' },
        port: { value: '587', source: 'default' },
        username: { value: '', source: 'default' },
        password: { value: '', source: 'default', has_value: false },
        from: { value: '', source: 'default' },
        tls: { value: 'starttls', source: 'default' },
      },
      registration: {
        mode: { value: 'invite', source: 'default' },
      },
      app: {
        name: { value: 'Skadia', source: 'default' },
        url: { value: 'http://localhost:5173', source: 'default' },
      },
      auth: {
        api_keys_enabled: { value: 'false', source: 'env', locked: true },
      },
    })

    render(<AdminSystemTab />, { wrapper })

    // LockedHint shows AUTH_API_KEYS_ENABLED and toggle is disabled.
    expect(await screen.findByText('AUTH_API_KEYS_ENABLED')).toBeInTheDocument()
    const apiKeysToggle = screen.getByRole('switch', { name: 'Persönliche API-Schlüssel erlauben' })
    expect(apiKeysToggle).toBeDisabled()
    expect(apiKeysToggle).toHaveAttribute('aria-checked', 'false')

    // Edit sibling app.name and click the Registration section Save button.
    const appNameInput = screen.getByDisplayValue('Skadia')
    await userEvent.clear(appNameInput)
    await userEvent.type(appNameInput, 'Skadia Club')

    const registrationSection = appNameInput.closest('section')
    expect(registrationSection).not.toBeNull()
    await userEvent.click(within(registrationSection!).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)
    })
    const payload = mocks.putAdminSettings.mock.calls[0][0] as Record<string, unknown>
    expect(payload['app.name']).toBe('Skadia Club')
    expect(payload).not.toHaveProperty('auth.api_keys_enabled')
  })
})
