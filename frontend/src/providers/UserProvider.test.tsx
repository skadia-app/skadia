import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UserMenu from '@/components/UserMenu'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import { readStoredLanguage } from '@/i18n/languagePreference'
import { resources } from '@/i18n/resources'

const authMock = vi.hoisted(() => ({
  getMe: vi.fn(),
  updateMe: vi.fn(),
}))

vi.mock('@/api/auth', () => ({
  getMe: authMock.getMe,
  updateMe: authMock.updateMe,
}))

import { UserProvider, useAccountToday, useUser } from './UserProvider'

const baseUser = {
  user_id: 'user-1',
  username: 'demo',
  display_name: 'Demo User',
  email: 'demo@example.test',
  is_admin: false,
  email_verified: true,
  has_password: true,
  must_change_password: false,
  registration_source: 'local',
  locale: 'de',
  units: 'metric',
  timezone: 'UTC',
}

function renderProvider(child = <PreferenceConsumer />) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <UserProvider>{child}</UserProvider>
      </I18nProvider>
    </QueryClientProvider>,
  )
  return { ...view, queryClient }
}

function PreferenceConsumer() {
  const { user, locale, units, timezone, setLocale, setUnits, setCurrency, setTimezone } = useUser()
  return (
    <div>
      <p data-testid="locale">{locale}</p>
      <p data-testid="units">{units}</p>
      <p data-testid="timezone">{timezone}</p>
      <p data-testid="currency">{user?.currency}</p>
      <button
        onClick={() => {
          void setLocale('en')
        }}
      >
        English
      </button>
      <button
        onClick={() => {
          void setUnits('imperial')
        }}
      >
        Imperial
      </button>
      <button
        onClick={() => {
          void setTimezone('Europe/Berlin')
        }}
      >
        Berlin
      </button>
      <button
        onClick={() => {
          void setCurrency('CHF')
        }}
      >
        Francs
      </button>
    </div>
  )
}

describe('UserProvider preferences', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    authMock.getMe.mockResolvedValue(baseUser)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    if (!i18n.hasResourceBundle('it', 'translation')) i18n.addResourceBundle('it', 'translation', resources.it)
  })

  it('updates the cached locale and switches the active i18n language', async () => {
    authMock.updateMe.mockResolvedValue({ ...baseUser, locale: 'en' })

    renderProvider()
    expect((await screen.findByTestId('locale')).textContent).toBe('de')

    await userEvent.click(screen.getByRole('button', { name: 'English' }))

    await waitFor(() => {
      expect(authMock.updateMe.mock.calls[0]?.[0]).toEqual({ locale: 'en' })
      expect(i18n.language).toBe('en')
      expect(screen.getByTestId('locale').textContent).toBe('en')
    })
  })

  it('applies and saves the profile locale after the user loads', async () => {
    authMock.getMe.mockResolvedValue({ ...baseUser, locale: 'fr' })

    renderProvider()

    await waitFor(() => {
      expect(i18n.language).toBe('fr')
      expect(readStoredLanguage()).toBe('fr')
    })
  })

  it('retries a saved locale after dismissing a download error without saving the profile again', async () => {
    i18n.removeResourceBundle('it', 'translation')
    const fetchCatalog = vi
      .fn()
      .mockResolvedValueOnce(new Response(null, { status: 503 }))
      .mockResolvedValueOnce(Response.json(resources.it))
    vi.stubGlobal('fetch', fetchCatalog)
    authMock.updateMe.mockResolvedValue({ ...baseUser, locale: 'it' })
    renderProvider(
      <MemoryRouter>
        <UserMenu />
      </MemoryRouter>,
    )

    await userEvent.click(await screen.findByRole('button', { name: 'Benutzermenü öffnen' }))
    const italian = screen.getByRole('button', { name: 'Italiano, Italian' })
    await userEvent.click(italian)
    const close = await screen.findByRole('button', { name: 'Schließen' })
    expect(italian).toHaveAttribute('aria-pressed', 'true')
    expect(i18n.language).toBe('de')
    expect(fetchCatalog).toHaveBeenCalledTimes(1)

    await userEvent.click(close)
    await userEvent.click(screen.getByRole('button', { name: 'Benutzermenü öffnen' }))
    await userEvent.click(screen.getByRole('button', { name: 'Italiano, Italian' }))
    await waitFor(() => expect(i18n.language).toBe('it'))
    expect(fetchCatalog).toHaveBeenCalledTimes(2)
    expect(authMock.updateMe).toHaveBeenCalledTimes(1)
  })

  it('updates the cached unit preference', async () => {
    authMock.updateMe.mockResolvedValue({ ...baseUser, units: 'imperial' })

    renderProvider()
    expect((await screen.findByTestId('units')).textContent).toBe('metric')

    await userEvent.click(screen.getByRole('button', { name: 'Imperial' }))

    await waitFor(() => {
      expect(authMock.updateMe.mock.calls[0]?.[0]).toEqual({ units: 'imperial' })
      expect(screen.getByTestId('units').textContent).toBe('imperial')
    })
  })

  it('updates the cached currency preference', async () => {
    authMock.updateMe.mockResolvedValue({ ...baseUser, currency: 'CHF' })

    const { queryClient } = renderProvider()
    queryClient.setQueryData(['gear', 'g1'], { currency: 'EUR' })

    await userEvent.click(await screen.findByRole('button', { name: 'Francs' }))

    await waitFor(() => {
      expect(authMock.updateMe.mock.calls[0]?.[0]).toEqual({ currency: 'CHF' })
      expect(screen.getByTestId('currency').textContent).toBe('CHF')
      expect(queryClient.getQueryState(['gear', 'g1'])?.isInvalidated).toBe(true)
    })
  })

  it('updates the cached timezone preference', async () => {
    authMock.updateMe.mockResolvedValue({ ...baseUser, timezone: 'Europe/Berlin' })

    const { queryClient } = renderProvider()
    expect((await screen.findByTestId('timezone')).textContent).toBe('UTC')

    // Cached days of other pages belong to the previous zone.
    queryClient.setQueryData(['health', 'overview'], {})
    queryClient.setQueryData(['calendar-pmc', '2026-01-01', '2026-01-31'], [])

    await userEvent.click(screen.getByRole('button', { name: 'Berlin' }))

    await waitFor(() => {
      expect(authMock.updateMe.mock.calls[0]?.[0]).toEqual({ timezone: 'Europe/Berlin' })
      expect(screen.getByTestId('timezone').textContent).toBe('Europe/Berlin')
      expect(queryClient.getQueryState(['health', 'overview'])?.isInvalidated).toBe(true)
      expect(queryClient.getQueryState(['calendar-pmc', '2026-01-01', '2026-01-31'])?.isInvalidated).toBe(true)
    })
    expect(authMock.getMe).toHaveBeenCalledTimes(1)
  })

  it('takes the current day from the zone of the account', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-06-15T11:30:00Z') })
    try {
      authMock.getMe.mockResolvedValue({ ...baseUser, timezone: 'Pacific/Kiritimati' })
      const Today = () => <p>{useAccountToday()}</p>
      renderProvider(<Today />)
      expect(await screen.findByText('2026-06-16')).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})
