import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { resources } from '@/i18n/resources'
import { LANGUAGE_STORAGE_KEY } from '@/i18n/languagePreference'
import { clearToken, setToken } from '@/lib/auth'
import { ThemeProvider } from '@/lib/theme'
import { ToastProvider } from '@/lib/toast'

const authMock = vi.hoisted(() => ({
  getAuthConfig: vi.fn(),
  register: vi.fn(),
  updateMe: vi.fn(),
}))

vi.mock('@/api/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/auth')>()),
  getAuthConfig: authMock.getAuthConfig,
  register: authMock.register,
  updateMe: authMock.updateMe,
}))

import ForgotPasswordPage from '@/pages/ForgotPasswordPage'
import LoginPage from '@/pages/LoginPage'
import RegisterPage from '@/pages/RegisterPage'
import PublicLayout from './PublicLayout'

function renderPublicRoutes(initialPath: string) {
  const queryClient = new QueryClient()
  return render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <ToastProvider>
          <MemoryRouter initialEntries={[initialPath]}>
            <Routes>
              <Route element={<PublicLayout />}>
                <Route path="/login" element={<LoginPage />} />
                <Route path="/register" element={<RegisterPage />} />
                <Route path="/forgot-password" element={<ForgotPasswordPage />} />
              </Route>
            </Routes>
          </MemoryRouter>
        </ToastProvider>
      </ThemeProvider>
    </QueryClientProvider>,
  )
}

function stubRefreshEndpoint(ok: boolean) {
  const fetchMock = vi.fn(async (_input: RequestInfo | URL) =>
    ok
      ? new Response(JSON.stringify({ token: 'refreshed-token' }), { status: 200 })
      : new Response('{}', { status: 401 }),
  )
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('public language selector', () => {
  afterEach(() => {
    clearToken()
    localStorage.removeItem('theme')
    document.documentElement.classList.remove('dark')
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    if (!i18n.hasResourceBundle('it', 'translation')) i18n.addResourceBundle('it', 'translation', resources.it)
  })

  beforeEach(() => {
    vi.clearAllMocks()
    authMock.register.mockResolvedValue({ status: 'verification_email_sent' })
    authMock.getAuthConfig.mockResolvedValue({
      registration_mode: 'open',
      social_providers: [],
      smtp_configured: true,
      bootstrap_mode: false,
    })
  })

  it.each([false, true])('keeps license and source links accessible during bootstrap=%s', async bootstrap => {
    authMock.getAuthConfig.mockResolvedValue({ bootstrap_mode: bootstrap, social_providers: [] })
    renderPublicRoutes('/login')
    if (bootstrap) await waitFor(() => expect(authMock.getAuthConfig).toHaveBeenCalledTimes(2))
    expect(screen.getByRole('link', { name: 'Lizenzen' })).toHaveAttribute('href', '/licenses')
    expect(screen.getByRole('link', { name: 'Skadia-Projekt' })).toHaveAttribute(
      'href',
      'https://github.com/skadia-app/skadia',
    )
  })

  it('offers every supported language on the login page', async () => {
    renderPublicRoutes('/login')

    const group = screen.getByRole('group', { name: 'Sprache' })
    const names = within(group)
      .getAllByRole('button')
      .map(button => button.getAttribute('aria-label'))
    expect(names).toEqual(['Deutsch, German', 'English', 'Français, French', 'Italiano, Italian', 'Español, Spanish'])
    expect(within(group).getByRole('button', { name: 'Deutsch, German' })).toHaveAttribute('aria-pressed', 'true')
    await waitFor(() => expect(authMock.getAuthConfig).toHaveBeenCalled())
  })

  it('switches the login page language immediately and saves the choice', async () => {
    renderPublicRoutes('/login')
    expect(screen.getByText('Melde dich an, um fortzufahren')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Español, Spanish' }))

    expect(await screen.findByText('Inicia sesión para continuar')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Español, Spanish' })).toHaveAttribute('aria-pressed', 'true')
    expect(window.localStorage.getItem(LANGUAGE_STORAGE_KEY)).toBe('es')
    expect(document.documentElement.lang).toBe('es')
  })

  it('keeps the chosen language when navigating to the registration page', async () => {
    renderPublicRoutes('/login')

    await userEvent.click(screen.getByRole('button', { name: 'English' }))
    await userEvent.click(await screen.findByRole('link', { name: 'Register' }))

    expect(await screen.findByText('Create account')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'English' })).toHaveAttribute('aria-pressed', 'true')

    await userEvent.click(screen.getByRole('button', { name: 'Français, French' }))
    expect(await screen.findByText('Créer un compte')).toBeInTheDocument()
  })

  it('shows the selector on the registration and password reset pages', () => {
    const { unmount } = renderPublicRoutes('/register')
    expect(screen.getByRole('group', { name: 'Sprache' })).toBeInTheDocument()
    unmount()

    renderPublicRoutes('/forgot-password')
    expect(screen.getByRole('group', { name: 'Sprache' })).toBeInTheDocument()
  })

  it.each(['ready', 'unavailable'])('registers in the chosen language when the catalog is %s', async state => {
    if (state === 'unavailable') {
      i18n.removeResourceBundle('it', 'translation')
      stubRefreshEndpoint(false)
      vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
        throw new Error('denied')
      })
    }
    const { container } = renderPublicRoutes('/register')
    await waitFor(() => expect(authMock.getAuthConfig).toHaveBeenCalled())

    await userEvent.click(screen.getByRole('button', { name: 'Italiano, Italian' }))
    await userEvent.type(container.querySelector('input[type="email"]')!, 'new@example.test')
    await userEvent.type(container.querySelector('input[autocomplete="username"]')!, 'new_user')
    const passwords = container.querySelectorAll('input[type="password"]')
    await userEvent.type(passwords[0]!, 'long enough password')
    await userEvent.type(passwords[1]!, 'long enough password')
    await userEvent.click(container.querySelector('button[type="submit"]')!)

    await waitFor(() => {
      expect(authMock.register).toHaveBeenCalledWith('new@example.test', 'new_user', 'long enough password', 'it')
    })
  })

  it('does not touch the profile or other tabs without a session', async () => {
    const fetchMock = stubRefreshEndpoint(false)
    renderPublicRoutes('/register')

    await userEvent.click(screen.getByRole('button', { name: 'English' }))

    expect(await screen.findByText('Create account')).toBeInTheDocument()
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1))
    expect(authMock.updateMe).not.toHaveBeenCalled()
  })

  it('saves the choice to the profile when a session is already in memory', async () => {
    setToken('in-memory-token')
    authMock.updateMe.mockResolvedValue({ locale: 'fr' })
    renderPublicRoutes('/forgot-password')

    await userEvent.click(screen.getByRole('button', { name: 'Français, French' }))

    await waitFor(() => expect(authMock.updateMe).toHaveBeenCalledWith({ locale: 'fr' }))
    expect(screen.getByRole('button', { name: 'Français, French' })).toHaveAttribute('aria-pressed', 'true')
    expect(window.localStorage.getItem(LANGUAGE_STORAGE_KEY)).toBe('fr')
  })

  it('restores the session on a cold start before saving to the profile', async () => {
    const fetchMock = stubRefreshEndpoint(true)
    authMock.updateMe.mockResolvedValue({ locale: 'it' })
    renderPublicRoutes('/forgot-password')

    await userEvent.click(screen.getByRole('button', { name: 'Italiano, Italian' }))

    await waitFor(() => expect(authMock.updateMe).toHaveBeenCalledWith({ locale: 'it' }))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(String(fetchMock.mock.calls[0]?.[0])).toContain('/auth/refresh')
  })

  it('still switches the page when the profile update fails', async () => {
    setToken('in-memory-token')
    authMock.updateMe.mockRejectedValue(new Error('internal_error'))
    renderPublicRoutes('/forgot-password')

    await userEvent.click(screen.getByRole('button', { name: 'Español, Spanish' }))

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Español, Spanish' })).toHaveAttribute('aria-pressed', 'true'),
    )
  })

  it('switches locally first and sends only the latest choice to the profile', async () => {
    setToken('in-memory-token')
    let releaseFirst: (me: unknown) => void = () => {}
    authMock.updateMe
      .mockImplementationOnce(() => new Promise(resolve => (releaseFirst = resolve)))
      .mockResolvedValue({ locale: 'es' })
    renderPublicRoutes('/forgot-password')

    await userEvent.click(screen.getByRole('button', { name: 'Français, French' }))
    await waitFor(() => expect(authMock.updateMe).toHaveBeenCalledTimes(1))
    await userEvent.click(screen.getByRole('button', { name: 'Italiano, Italian' }))
    await userEvent.click(screen.getByRole('button', { name: 'Español, Spanish' }))
    // The page already shows the latest choice while the first save is still pending.
    expect(screen.getByRole('button', { name: 'Español, Spanish' })).toHaveAttribute('aria-pressed', 'true')

    releaseFirst({ locale: 'fr' })

    await waitFor(() => expect(authMock.updateMe).toHaveBeenCalledTimes(2))
    expect(authMock.updateMe.mock.calls.map(call => call[0])).toEqual([{ locale: 'fr' }, { locale: 'es' }])
  })

  it('toggles the color scheme on public auth pages', async () => {
    renderPublicRoutes('/login')

    const toggle = screen.getByRole('button', { name: 'Farbschema umschalten' })
    expect(document.documentElement.classList.contains('dark')).toBe(false)

    await userEvent.click(toggle)
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    await userEvent.click(toggle)
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })
})
