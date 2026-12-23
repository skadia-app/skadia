import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AuthConfig } from '@/api/auth'
import { i18n } from '@/i18n/i18n'
import RegisterPage from './RegisterPage'

const open: AuthConfig = { registration_mode: 'open', social_providers: [], smtp_configured: true }

/** Answers the settings request with config and the registration with the given response. */
function serve(config: AuthConfig | null, answer = () => new Response('{}')) {
  const request = vi.fn(async (input: RequestInfo | URL) => {
    if (!String(input).endsWith('/auth/config')) return answer()
    return config ? Response.json(config) : new Response('', { status: 503 })
  })
  vi.stubGlobal('fetch', request)
  render(
    <MemoryRouter>
      <RegisterPage />
    </MemoryRouter>,
  )
  return request
}

async function submit() {
  const button = screen.getByRole('button', { name: 'Registrieren' })
  await vi.waitFor(() => expect(button).toHaveProperty('disabled', false))
  const fill = (label: string, value: string) =>
    fireEvent.change(screen.getByPlaceholderText(label), { target: { value } })
  fill('E-Mail', 'rider@example.net')
  fill('Benutzername', 'rider')
  fill('Passwort (min. 10 Zeichen)', 'long-enough-1')
  fill('Passwort bestätigen', 'long-enough-1')
  fireEvent.click(button)
}

beforeEach(() => i18n.changeLanguage('de'))
afterEach(() => vi.unstubAllGlobals())

describe('RegisterPage', () => {
  it('says before any input that the server cannot send mail', async () => {
    serve({ ...open, smtp_configured: false })
    expect(await screen.findByText(/E-Mail-Versand nicht eingerichtet/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Registrieren' })).toHaveProperty('disabled', true)
  })

  it.each<Partial<AuthConfig>>([{ bootstrap_mode: true }, { registration_mode: 'approval' }])(
    'keeps registration open without mail for %o',
    async change => {
      serve({ ...open, smtp_configured: false, ...change })
      await vi.waitFor(() =>
        expect(screen.getByRole('button', { name: 'Registrieren' })).toHaveProperty('disabled', false),
      )
      expect(screen.queryByText(/E-Mail-Versand nicht eingerichtet/)).toBeNull()
    },
  )

  it('offers to load the settings again', async () => {
    const request = serve(null)
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut versuchen' }))
    await vi.waitFor(() => expect(request).toHaveBeenCalledTimes(2))
  })

  it.each([
    [429, 'too_many_requests', '1200', /in 20 min erneut/],
    [429, 'too_many_requests', '', /Bitte warte einen Moment/],
    [503, 'configuration_unavailable', '5', /Server-Einstellungen/],
    [400, 'password_compromised', '', /Datenleck/],
  ])('explains %i %s', async (status, error, wait, message) => {
    serve(open, () => Response.json({ error }, { status, headers: wait ? { 'Retry-After': wait } : {} }))
    await submit()
    expect(await screen.findByText(message)).toBeTruthy()
  })

  it('names a lost connection', async () => {
    serve(open, () => {
      throw new TypeError('Failed to fetch')
    })
    await submit()
    expect(await screen.findByText('Verbindungsfehler')).toBeTruthy()
  })

  it('does not promise a mail when the account waits for approval', async () => {
    serve({ ...open, registration_mode: 'approval', smtp_configured: false }, () =>
      Response.json({ status: 'created' }, { status: 201 }),
    )
    await submit()
    expect(await screen.findByText(/wartet auf Freischaltung/)).toBeTruthy()
    expect(screen.queryByText(/Bestätigungs-E-Mail/)).toBeNull()
  })
})
