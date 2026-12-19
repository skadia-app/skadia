import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AdminSystemTab from './AdminSystemTab'

const mocks = vi.hoisted(() => ({
  getAdminSettings: vi.fn(),
  putAdminSettings: vi.fn(),
  getEmailTemplates: vi.fn(),
  saveEmailTemplate: vi.fn(),
  resetEmailTemplate: vi.fn(),
  sendEmailTemplateTest: vi.fn(),
  sendTestEmail: vi.fn(),
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: mocks.getAdminSettings,
  getEmailTemplates: mocks.getEmailTemplates,
  previewEmailTemplate: vi.fn(),
  putAdminSettings: mocks.putAdminSettings,
  resetEmailTemplate: mocks.resetEmailTemplate,
  saveEmailTemplate: mocks.saveEmailTemplate,
  sendEmailTemplateTest: mocks.sendEmailTemplateTest,
  sendTestEmail: mocks.sendTestEmail,
}))

function emailTemplate(locale: string, overrides: Record<string, unknown> = {}) {
  return {
    key: 'future_template',
    locale,
    subject: `Subject ${locale}`,
    html: '<p>Body</p>',
    text: 'Body',
    enabled: true,
    source: 'default',
    override_locales: [],
    ...overrides,
  }
}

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
    mocks.getEmailTemplates.mockImplementation(async (locale: string) => [emailTemplate(locale)])
    mocks.saveEmailTemplate.mockResolvedValue(undefined)
    mocks.resetEmailTemplate.mockResolvedValue(undefined)
    mocks.sendTestEmail.mockResolvedValue(undefined)
  })

  it('edits email templates per language and shows which languages are customized', async () => {
    mocks.getEmailTemplates.mockImplementation(async (locale: string) => [
      emailTemplate(locale, {
        key: 'verify_email',
        source: locale === 'fr' ? 'db' : 'default',
        override_locales: ['de', 'fr'],
      }),
    ])
    render(<AdminSystemTab />, { wrapper })

    // The editor starts in the interface language (German in tests).
    expect(await screen.findByDisplayValue('Subject de')).toBeInTheDocument()
    expect(mocks.getEmailTemplates).toHaveBeenCalledWith('de')
    expect(screen.getByText('Angepasst: Deutsch, Français')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^Français/ })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByRole('button', { name: /^Français/ })).toHaveTextContent('Angepasst')
    expect(screen.getByRole('button', { name: /^Italiano/ })).toHaveTextContent('Standard')

    await userEvent.click(screen.getByRole('button', { name: /^Français/ }))
    expect(await screen.findByDisplayValue('Subject fr')).toBeInTheDocument()
    expect(mocks.getEmailTemplates).toHaveBeenCalledWith('fr')
    expect(screen.getByRole('button', { name: /^Français/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByText('Angepasster Text für Français')).toBeInTheDocument()

    const emailSection = screen.getByDisplayValue('Subject fr').closest('section')
    expect(emailSection).not.toBeNull()
    await userEvent.click(within(emailSection!).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => {
      expect(mocks.saveEmailTemplate).toHaveBeenCalledWith('verify_email', 'fr', {
        subject: 'Subject fr',
        html: '<p>Body</p>',
        text: 'Body',
        enabled: true,
      })
    })

    await userEvent.click(within(emailSection!).getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    await waitFor(() => {
      expect(mocks.resetEmailTemplate).toHaveBeenCalledWith('verify_email', 'fr')
    })
  })

  it('uses an unknown label for unrecognized email template keys', async () => {
    render(<AdminSystemTab />, { wrapper })

    expect(await screen.findByText('Unbekannte Vorlage')).toBeInTheDocument()
    expect(screen.queryByText('future_template')).not.toBeInTheDocument()
  })

  it('asks before discarding unsaved edits when switching language or template', async () => {
    mocks.getEmailTemplates.mockImplementation(async (locale: string) => [
      emailTemplate(locale, { key: 'verify_email' }),
      emailTemplate(locale, { key: 'reset_password', subject: `Reset ${locale}` }),
    ])
    render(<AdminSystemTab />, { wrapper })

    const subjectInput = await screen.findByDisplayValue('Subject de')
    await userEvent.type(subjectInput, ' edited')

    // Switching the language with unsaved edits asks first; cancelling keeps them.
    await userEvent.click(screen.getByRole('button', { name: /^Français/ }))
    expect(await screen.findByText('Änderungen verwerfen?')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(screen.queryByText('Änderungen verwerfen?')).not.toBeInTheDocument()
    expect(screen.getByDisplayValue('Subject de edited')).toBeInTheDocument()
    expect(mocks.getEmailTemplates).not.toHaveBeenCalledWith('fr')

    // Switching the template asks as well; confirming discards the edits.
    await userEvent.click(screen.getByRole('button', { name: /Passwort zurücksetzen/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Änderungen verwerfen' }))
    expect(await screen.findByDisplayValue('Reset de')).toBeInTheDocument()

    // Without edits the language switches directly.
    await userEvent.click(screen.getByRole('button', { name: /^Français/ }))
    expect(await screen.findByDisplayValue('Reset fr')).toBeInTheDocument()
    expect(screen.queryByText('Änderungen verwerfen?')).not.toBeInTheDocument()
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

  it('names the variable the server reports as locking a field', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      app: {
        name: { value: 'Skadia', source: 'default' },
        url: { value: 'https://app.example.test', source: 'env', locked: true, env_var: 'FRONTEND_URL' },
      },
    })

    render(<AdminSystemTab />, { wrapper })

    expect(await screen.findByText('FRONTEND_URL')).toBeInTheDocument()
    expect(screen.queryByText('APP_URL')).not.toBeInTheDocument()
    expect(screen.getByDisplayValue('https://app.example.test')).toBeDisabled()
  })

  it('identifies an unavailable stored URL rather than presenting a verified http setting', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      app: { ...loaded.app, url: { value: 'http://localhost:5173', source: 'default', unavailable: true } },
    })
    render(<AdminSystemTab />, { wrapper })
    expect(await screen.findByRole('alert')).toHaveTextContent('Die gespeicherte App-URL ist nicht verfügbar')
  })

  it('offers correction rather than waiting for an invalid stored URL', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      app: {
        ...loaded.app,
        url: { value: 'http://localhost:5173', source: 'default', invalid: true, unavailable: true },
      },
    })
    render(<AdminSystemTab />, { wrapper })
    expect(await screen.findByRole('alert')).toHaveTextContent('Korrigiere die URL hier oder setze sie zurück')
    expect(screen.getByDisplayValue('http://localhost:5173')).not.toBeDisabled()
  })

  it('explains an invalid environment URL without enabling edits', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      app: {
        ...loaded.app,
        url: { value: 'http://localhost:5173', source: 'env', locked: true, invalid: true, env_var: 'APP_URL_FILE' },
      },
    })
    render(<AdminSystemTab />, { wrapper })
    expect(await screen.findByRole('alert')).toHaveTextContent('APP_URL_FILE ist ungültig')
    expect(screen.getByDisplayValue('http://localhost:5173')).toBeDisabled()
    const section = screen.getByDisplayValue('Skadia').closest('section')
    await userEvent.click(within(section!).getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).not.toHaveBeenCalled()
  })

  it('omits an untouched app URL from an unrelated form save', async () => {
    render(<AdminSystemTab />, { wrapper })
    const name = await screen.findByDisplayValue('Skadia')
    await userEvent.clear(name)
    await userEvent.type(name, 'Example Club')
    const section = name.closest('section')
    await userEvent.click(within(section!).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
    expect(mocks.putAdminSettings.mock.calls[0][0]).toEqual({ 'app.name': 'Example Club' })
    expect(mocks.putAdminSettings.mock.calls[0][0]).not.toHaveProperty('app.url')
  })

  it('omits a URL edit reverted to the loaded value but sends an explicit reset', async () => {
    render(<AdminSystemTab />, { wrapper })
    const url = await screen.findByDisplayValue('http://localhost:5173')
    await userEvent.type(url, '/edited')
    await userEvent.clear(url)
    await userEvent.type(url, 'http://localhost:5173')
    const section = url.closest('section')!
    await userEvent.click(within(section).getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).not.toHaveBeenCalled()
    await userEvent.clear(url)
    await userEvent.click(within(section).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
    expect(mocks.putAdminSettings.mock.calls[0][0]).toEqual({ 'app.url': null })
  })

  it('sends only an edited URL, leaving unavailable sibling fallbacks untouched', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      registration: { mode: { value: 'invite', source: 'default', unavailable: true } },
      auth: { api_keys_enabled: { value: 'false', source: 'default', unavailable: true } },
    })
    render(<AdminSystemTab />, { wrapper })
    const url = await screen.findByDisplayValue('http://localhost:5173')
    await userEvent.clear(url)
    await userEvent.type(url, 'http://localhost:8080')
    await userEvent.click(within(url.closest('section')!).getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.putAdminSettings).toHaveBeenCalledExactlyOnceWith({ 'app.url': 'http://localhost:8080' }),
    )
  })

  it.each(['registration.mode', 'auth.api_keys_enabled'])('saves only the changed %s value', async key => {
    render(<AdminSystemTab />, { wrapper })
    const name = await screen.findByDisplayValue('Skadia')
    const section = within(name.closest('section')!)
    if (key === 'registration.mode') {
      await userEvent.click(section.getAllByRole('radio').find(input => input.getAttribute('value') === 'approval')!)
    } else {
      await userEvent.click(section.getByRole('switch', { name: 'Persönliche API-Schlüssel erlauben' }))
    }
    await userEvent.click(section.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.putAdminSettings).toHaveBeenCalledExactlyOnceWith({
        [key]: key === 'registration.mode' ? 'approval' : 'false',
      }),
    )
  })

  it('resets supported editable values explicitly', async () => {
    const loaded = await mocks.getAdminSettings()
    mocks.getAdminSettings.mockResolvedValue({
      ...loaded,
      registration: { mode: { value: 'approval', source: 'db' } },
      auth: { api_keys_enabled: { value: 'false', source: 'db' } },
      app: { name: { value: 'Example Club', source: 'db' }, url: { value: 'http://localhost:8080', source: 'db' } },
    })
    render(<AdminSystemTab />, { wrapper })
    const name = await screen.findByDisplayValue('Example Club')
    const section = within(name.closest('section')!)
    await userEvent.click(section.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    await userEvent.click(section.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.putAdminSettings).toHaveBeenCalledExactlyOnceWith({
        'registration.mode': 'invite',
        'auth.api_keys_enabled': 'true',
        'app.name': null,
        'app.url': null,
      }),
    )
  })

  it('never sends unsupported settings, even after reset', async () => {
    mocks.getAdminSettings.mockResolvedValue({ app: { name: { value: 'Example Club', source: 'db' } } })
    render(<AdminSystemTab />, { wrapper })
    const name = await screen.findByDisplayValue('Example Club')
    const section = within(name.closest('section')!)
    await userEvent.click(section.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    await userEvent.click(section.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledExactlyOnceWith({ 'app.name': null }))
  })

  it('keeps edited values dirty after a failed save and omits reverted edits', async () => {
    mocks.putAdminSettings.mockRejectedValueOnce(new Error('Save unavailable'))
    render(<AdminSystemTab />, { wrapper })
    const name = await screen.findByDisplayValue('Skadia')
    const section = within(name.closest('section')!)
    await userEvent.type(name, ' Club')
    const toggle = section.getByRole('switch', { name: 'Persönliche API-Schlüssel erlauben' })
    await userEvent.click(toggle)
    await userEvent.click(toggle)
    await userEvent.click(section.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
    await userEvent.click(section.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2))
    for (const [payload] of mocks.putAdminSettings.mock.calls) expect(payload).toEqual({ 'app.name': 'Skadia Club' })
  })

  describe('switching the app URL to https', () => {
    const jsdomEnv = (globalThis as unknown as { jsdom: { reconfigure: (o: { url: string }) => void } }).jsdom
    const originalUrl = window.location.href
    afterEach(() => {
      jsdomEnv.reconfigure({ url: originalUrl })
      Reflect.deleteProperty(window, 'isSecureContext')
    })

    // jsdom does not compute isSecureContext, so each page states it.
    function openPage(pageUrl: string, secureContext: boolean) {
      jsdomEnv.reconfigure({ url: pageUrl })
      Object.defineProperty(window, 'isSecureContext', { value: secureContext, configurable: true })
      render(<AdminSystemTab />, { wrapper })
    }

    async function saveSection(input: HTMLElement) {
      const section = input.closest('section')
      expect(section).not.toBeNull()
      await userEvent.click(within(section!).getByRole('button', { name: 'Speichern' }))
    }

    async function enterAppUrlAndSave(pageUrl: string, secureContext: boolean, appUrl: string) {
      openPage(pageUrl, secureContext)
      const input = await screen.findByDisplayValue('http://localhost:5173')
      await userEvent.clear(input)
      await userEvent.type(input, appUrl)
      await saveSection(input)
    }

    function storeAppUrl(url: string) {
      mocks.getAdminSettings.mockResolvedValue({
        registration: { mode: { value: 'invite', source: 'default' } },
        app: {
          name: { value: 'Skadia', source: 'default' },
          url: { value: url, source: 'db' },
        },
        auth: { api_keys_enabled: { value: 'true', source: 'default' } },
      })
    }

    it('asks first on a page that is not a secure context and saves only after confirming', async () => {
      await enterAppUrlAndSave('http://192.0.2.10:8080/settings', false, 'https://app.example.test')

      expect(await screen.findByText('Zur https-Adresse wechseln?')).toBeInTheDocument()
      expect(screen.getByText(/https:\/\/app\.example\.test öffnen/)).toBeInTheDocument()
      expect(mocks.putAdminSettings).not.toHaveBeenCalled()

      await userEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
      expect(mocks.putAdminSettings).not.toHaveBeenCalled()

      const section = screen.getByDisplayValue('https://app.example.test').closest('section')
      await userEvent.click(within(section!).getByRole('button', { name: 'Speichern' }))
      await userEvent.click(await screen.findByRole('button', { name: 'Trotzdem speichern' }))
      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(mocks.putAdminSettings.mock.calls[0][0]).toMatchObject({ 'app.url': 'https://app.example.test' })
    })

    it('saves directly on a page served over https', async () => {
      await enterAppUrlAndSave('https://app.example.test/settings', true, 'https://app.example.test')

      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
    })

    it('saves directly on http://localhost, which browsers treat as secure', async () => {
      await enterAppUrlAndSave('http://localhost:5173/settings', true, 'https://app.example.test')

      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
    })

    it('saves an http app URL directly', async () => {
      await enterAppUrlAndSave('http://192.0.2.10:8080/settings', false, 'http://192.0.2.10:8080')

      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
    })

    it('omits an unchanged https app URL without asking for confirmation', async () => {
      storeAppUrl('https://app.example.test')
      openPage('http://192.0.2.10:8080/settings', false)
      await saveSection(await screen.findByDisplayValue('https://app.example.test'))

      expect(mocks.putAdminSettings).not.toHaveBeenCalled()
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
    })

    it('warns that a browser may retain HSTS when returning to http', async () => {
      storeAppUrl('https://app.example.test')
      openPage('https://app.example.test/settings', true)
      const input = await screen.findByDisplayValue('https://app.example.test')
      await userEvent.clear(input)
      await userEvent.type(input, 'http://app.example.test')
      expect(screen.getByText(/HTTPS-Pflicht \(HSTS\)/)).toBeInTheDocument()
      await saveSection(input)
      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(mocks.putAdminSettings.mock.calls[0][0]).toMatchObject({ 'app.url': 'http://app.example.test' })
    })

    it('saves a change from one https app URL to another directly', async () => {
      storeAppUrl('https://app.example.test')
      openPage('http://192.0.2.10:8080/settings', false)
      const input = await screen.findByDisplayValue('https://app.example.test')
      await userEvent.clear(input)
      await userEvent.type(input, 'https://other.example.test')
      await saveSection(input)

      await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1))
      expect(screen.queryByText('Zur https-Adresse wechseln?')).not.toBeInTheDocument()
    })
  })

  it('tests configured SMTP and preserves a stored password when saving', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      smtp: {
        host: { value: 'smtp.example.com', source: 'db' },
        port: { value: '587', source: 'db' },
        username: { value: 'test@example.com', source: 'db' },
        password: { value: '', source: 'db', has_value: true },
        from: { value: 'sender@example.com', source: 'db' },
        tls: { value: 'starttls', source: 'db' },
      },
    })
    render(<AdminSystemTab />, { wrapper })

    const host = await screen.findByDisplayValue('smtp.example.com')
    const form = within(host.closest('section')!)
    expect(form.getByDisplayValue('***')).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Test senden' })).toBeEnabled()
    await userEvent.click(form.getByRole('button', { name: 'Test-E-Mail senden' }))
    expect(mocks.sendTestEmail).toHaveBeenCalledTimes(1)

    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledWith(
      expect.objectContaining({ 'smtp.password': '***', 'smtp.host': 'smtp.example.com' }),
    )
  })

  it('displays the missing OAuth encryption warning and keeps locked fields disabled', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      _meta: { oauth_encryption_configured: 'false' },
      social: {
        strava_client_id: { value: 'example-client', source: 'env', locked: true },
        strava_client_secret: { value: '', source: 'env', locked: true, has_value: true },
      },
    })
    render(<AdminSystemTab />, { wrapper })

    expect(await screen.findByText(/OAUTH_ENCRYPTION_KEY fehlt/)).toBeInTheDocument()
    expect(screen.queryByPlaceholderText('Client ID')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /^Strava/ }))
    expect(screen.getByDisplayValue('example-client')).toBeDisabled()
    expect(screen.getByPlaceholderText('Client Secret')).toHaveValue('***')
    expect(screen.getByPlaceholderText('Client Secret')).toBeDisabled()
  })

  it('keeps S3 library sync unavailable and confirms disabling compression before saving', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      _meta: { storage_backend: 's3' },
      timescale: { compression: { value: 'true', source: 'db' } },
    })
    render(<AdminSystemTab />, { wrapper })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    expect(compression).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('switch', { name: 'Library Sync aktivieren' })).toBeDisabled()
    expect(screen.getByRole('switch', { name: 'Library Sync Auto-Import aktivieren' })).toBeDisabled()
    const form = within(compression.closest('section')!)

    await userEvent.click(compression)
    expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
    await userEvent.click(form.getByRole('button', { name: 'Abbrechen' }))
    expect(compression).toHaveAttribute('aria-checked', 'true')

    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(compression).toHaveAttribute('aria-checked', 'false')
    expect(mocks.putAdminSettings).not.toHaveBeenCalled()
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledWith(expect.objectContaining({ 'timescale.compression': 'false' }))
  })
})
