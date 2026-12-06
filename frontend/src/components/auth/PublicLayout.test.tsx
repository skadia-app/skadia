import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { LANGUAGE_STORAGE_KEY } from '@/i18n/languagePreference'
import { ToastProvider } from '@/lib/toast'

const authMock = vi.hoisted(() => ({
  getAuthConfig: vi.fn(),
}))

vi.mock('@/api/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/auth')>()),
  getAuthConfig: authMock.getAuthConfig,
}))

import ForgotPasswordPage from '@/pages/ForgotPasswordPage'
import LoginPage from '@/pages/LoginPage'
import RegisterPage from '@/pages/RegisterPage'
import PublicLayout from './PublicLayout'

function renderPublicRoutes(initialPath: string) {
  return render(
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
    </ToastProvider>,
  )
}

describe('public language selector', () => {
  beforeEach(() => {
    authMock.getAuthConfig.mockResolvedValue({
      registration_mode: 'open',
      social_providers: [],
      smtp_configured: true,
      bootstrap_mode: false,
    })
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
})
