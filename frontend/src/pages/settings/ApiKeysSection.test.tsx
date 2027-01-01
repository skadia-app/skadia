import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  getMyAPIKeys: vi.fn(),
  createMyAPIKey: vi.fn(),
  revokeMyAPIKey: vi.fn(),
  addToast: vi.fn(),
  isAdmin: false,
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({
    user: {
      user_id: '00000000-0000-0000-0000-000000000001',
      username: 'runner',
      is_admin: mocks.isAdmin,
      locale: 'en',
      units: 'metric',
    },
  }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    getMyAPIKeys: mocks.getMyAPIKeys,
    createMyAPIKey: mocks.createMyAPIKey,
    revokeMyAPIKey: mocks.revokeMyAPIKey,
  }
})

import ApiKeysSection from './ApiKeysSection'

let qc: QueryClient

function renderSection() {
  qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <I18nProvider>
      <QueryClientProvider client={qc}>
        <ApiKeysSection />
      </QueryClientProvider>
    </I18nProvider>,
  )
}

describe('ApiKeysSection', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    mocks.isAdmin = false
    await i18n.changeLanguage('en')
  })

  it('hides admin scopes for non-admins, supports presets, reveals key once and clears on close', async () => {
    mocks.getMyAPIKeys.mockResolvedValue({
      api_keys_enabled: true,
      api_keys: [],
      max_active_keys: 25,
      active_count: 0,
      available_scopes: [
        'activities:upload',
        'activities:read',
        'health:read',
        'gear:read',
        'routes:read',
        'profile:read',
      ],
    })
    mocks.createMyAPIKey.mockResolvedValue({
      api_key: {
        id: 'key-1',
        name: 'Cron Sync',
        key_prefix: 'ska_aaaaaaaa',
        scopes: ['activities:read', 'health:read', 'gear:read', 'routes:read', 'profile:read'],
        status: 'active',
        created_at: '2026-12-02T10:00:00Z',
        expires_at: '2027-03-02T10:00:00Z',
        revoked_at: null,
        last_used_at: null,
        last_used_ip: null,
      },
      key: `ska_${'a'.repeat(43)}`,
    })

    renderSection()

    const createBtn = await screen.findByRole('button', { name: 'Create API Key' })
    await userEvent.click(createBtn)

    // Admin scopes must not appear for non-admin users.
    expect(screen.queryByText('admin:full')).not.toBeInTheDocument()
    expect(screen.queryByText('admin:ops')).not.toBeInTheDocument()

    // Select Read-Only preset and name key.
    await userEvent.type(screen.getByLabelText('Key name'), 'Cron Sync')
    await userEvent.click(screen.getByRole('button', { name: 'Read-Only' }))

    const submitButtons = screen.getAllByRole('button', { name: 'Create API Key' })
    await userEvent.click(submitButtons[submitButtons.length - 1])

    await waitFor(() => {
      expect(mocks.createMyAPIKey).toHaveBeenCalledWith({
        name: 'Cron Sync',
        scopes: ['activities:read', 'health:read', 'gear:read', 'routes:read', 'profile:read'],
        expires_in_days: 90,
      })
    })

    // One-time reveal modal shows plaintext key and blocks close until acknowledged.
    const revealedEl = await screen.findByTestId('revealed-api-key')
    expect(revealedEl).toHaveTextContent(`ska_${'a'.repeat(43)}`)

    const closeBtn = screen.getByRole('button', { name: 'Close' })
    expect(closeBtn).toBeDisabled()

    await userEvent.click(screen.getByLabelText('I have copied and safely stored this API key.'))
    expect(closeBtn).toBeEnabled()
    await userEvent.click(closeBtn)

    // Plaintext key is removed from DOM/state after closing and was never cached.
    expect(screen.queryByTestId('revealed-api-key')).not.toBeInTheDocument()
    const mutations = qc.getMutationCache().getAll()
    expect(mutations).toHaveLength(1)
    expect(JSON.stringify(mutations.map(mutation => mutation.state))).not.toContain('a'.repeat(43))
  })

  it('enforces admin:full warning gate and 90-day expiry cap for admins', async () => {
    mocks.isAdmin = true
    mocks.getMyAPIKeys.mockResolvedValue({
      api_keys_enabled: true,
      api_keys: [],
      max_active_keys: 25,
      active_count: 0,
      available_scopes: ['activities:upload', 'admin:ops', 'admin:full'],
    })

    renderSection()

    await userEvent.click(await screen.findByRole('button', { name: 'Create API Key' }))
    await userEvent.type(screen.getByLabelText('Key name'), 'Admin Automation')

    // Never option exists before admin:full is selected.
    const expirySelect = screen.getByLabelText('Expiration') as HTMLSelectElement
    expect(screen.getByRole('option', { name: 'Never expires' })).toBeInTheDocument()
    await userEvent.selectOptions(expirySelect, 'never')
    expect(expirySelect.value).toBe('never')

    // Selecting admin:full hides Never + 365 days, resets expiry to 90, shows warning & blocks submit until checked.
    await userEvent.click(screen.getByLabelText(/admin:full/))

    expect(screen.queryByRole('option', { name: 'Never expires' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: '365 days' })).not.toBeInTheDocument()
    expect(expirySelect.value).toBe('90')
    expect(screen.getByText(/full administrative control/i)).toBeInTheDocument()

    const submitButtons = screen.getAllByRole('button', { name: 'Create API Key' })
    const submitBtn = submitButtons[submitButtons.length - 1]
    expect(submitBtn).toBeDisabled()

    await userEvent.click(screen.getByLabelText(/I understand the impact of admin:full/))
    expect(submitBtn).toBeEnabled()
  })

  it('shows disabled banner from GET /auth/api-keys while allowing revoke of existing keys', async () => {
    mocks.getMyAPIKeys.mockResolvedValue({
      api_keys_enabled: false,
      api_keys: [
        {
          id: 'key-existing',
          name: 'Phone Upload',
          key_prefix: 'ska_abcd1234',
          scopes: ['activities:upload'],
          status: 'active',
          created_at: '2026-12-01T10:00:00Z',
          expires_at: null,
          revoked_at: null,
          last_used_at: '2026-12-02T09:00:00Z',
          last_used_ip: '192.0.2.10',
        },
      ],
      max_active_keys: 25,
      active_count: 1,
      available_scopes: ['activities:upload'],
    })
    mocks.revokeMyAPIKey.mockResolvedValue({ status: 'api_key_revoked' })

    renderSection()

    expect(await screen.findByText(/currently disabled by an administrator/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Create API Key' })).toBeDisabled()
    expect(screen.getByText('Phone Upload')).toBeInTheDocument()
    expect(screen.getByText('192.0.2.10')).toBeInTheDocument()

    // Revoke still works when disabled.
    await userEvent.click(screen.getByRole('button', { name: 'Revoke' }))
    const confirmButtons = screen.getAllByRole('button', { name: 'Revoke' })
    await userEvent.click(confirmButtons[confirmButtons.length - 1])

    await waitFor(() => {
      expect(mocks.revokeMyAPIKey).toHaveBeenCalledWith('key-existing')
    })
  })

  it('clamps custom max-date expiry for admin:full to <= 90 days and hides admin section if available_scopes excludes admin:ops', async () => {
    mocks.isAdmin = true
    mocks.getMyAPIKeys.mockResolvedValue({
      api_keys_enabled: true,
      api_keys: [],
      max_active_keys: 25,
      active_count: 0,
      available_scopes: ['activities:upload', 'admin:ops', 'admin:full'],
    })
    mocks.createMyAPIKey.mockResolvedValue({
      api_key: {
        id: 'key-admin-custom',
        name: 'Custom Admin',
        key_prefix: 'ska_admin999',
        scopes: ['admin:full'],
        status: 'active',
        created_at: '2026-12-02T10:00:00Z',
        expires_at: '2027-03-02T10:00:00Z',
        revoked_at: null,
        last_used_at: null,
        last_used_ip: null,
      },
      key: 'ska_admin999_secret',
    })

    const { unmount } = renderSection()

    await userEvent.click(await screen.findByRole('button', { name: 'Create API Key' }))
    await userEvent.type(screen.getByPlaceholderText(/e\.g\./i), 'Custom Admin')
    await userEvent.selectOptions(screen.getByLabelText(/Expiration/i), 'custom')

    const dateInput = document.querySelector('input[type="date"]') as HTMLInputElement
    expect(dateInput).not.toBeNull()

    // Select admin:full and set date to its max allowed day (90 days from now).
    await userEvent.click(screen.getByLabelText(/admin:full/))
    await userEvent.click(screen.getByLabelText(/I understand the impact of admin:full/))

    const maxDate = dateInput.max
    await userEvent.clear(dateInput)
    await userEvent.type(dateInput, maxDate)

    const beforeSubmit = Date.now()
    const submitBtns = screen.getAllByRole('button', { name: 'Create API Key' })
    await userEvent.click(submitBtns[submitBtns.length - 1])

    await waitFor(() => {
      expect(mocks.createMyAPIKey).toHaveBeenCalledTimes(1)
    })
    const submitted = mocks.createMyAPIKey.mock.calls[0][0] as { expires_at?: string }
    expect(submitted.expires_at).toBeTruthy()
    const submittedMs = new Date(submitted.expires_at!).getTime()
    expect(submittedMs).toBeLessThanOrEqual(beforeSubmit + 90 * 24 * 60 * 60 * 1000)

    unmount()

    // Now simulate a demoted admin whose cached user.is_admin is still true but GET /auth/api-keys omits admin scopes.
    mocks.getMyAPIKeys.mockResolvedValue({
      api_keys_enabled: true,
      api_keys: [],
      max_active_keys: 25,
      active_count: 0,
      available_scopes: ['activities:upload', 'activities:read'],
    })
    renderSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Create API Key' }))
    expect(screen.queryByRole('checkbox', { name: /admin:ops/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /admin:full/i })).not.toBeInTheDocument()
  })
})
