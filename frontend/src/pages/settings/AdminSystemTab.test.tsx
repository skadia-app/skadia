import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import AdminSystemTab from './AdminSystemTab'

const mocks = vi.hoisted(() => ({
  addToast: vi.fn(),
  getAdminSettings: vi.fn(),
  putAdminSettings: vi.fn(),
  getEmailTemplates: vi.fn(),
  saveEmailTemplate: vi.fn(),
  resetEmailTemplate: vi.fn(),
  sendEmailTemplateTest: vi.fn(),
  sendTestEmail: vi.fn(),
}))

vi.mock('@/api/adminSettings', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/adminSettings')>()),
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

vi.mock('@/api/encryption', () => ({
  fetchEncryptionUsage: async () => ({ can_store: true, keys: [], outdated: 0, settled: true, unusable: [] }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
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
    mocks.putAdminSettings.mockImplementation(async (updates: Record<string, string | null>) => ({
      status: 'settings_updated',
      changed: Object.keys(updates),
    }))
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

  it('leaves email fields set by the environment out of the save', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      smtp: {
        host: { value: '', source: 'default' },
        port: { value: '587', source: 'env', locked: true },
        username: { value: '', source: 'default' },
        password: { value: '', source: 'default', has_value: false },
        from: { value: '', source: 'default' },
        tls: { value: 'starttls', source: 'env', locked: true },
      },
    })
    render(<AdminSystemTab />, { wrapper })

    const host = await screen.findByPlaceholderText('smtp.example.com')
    const form = within(host.closest('section')!)
    await userEvent.type(host, 'mail.example.test')
    await userEvent.type(form.getByPlaceholderText('noreply@example.com'), 'sender@example.test')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledWith({
      'smtp.host': 'mail.example.test',
      'smtp.username': null,
      'smtp.password': null,
      'smtp.from': 'sender@example.test',
    })
  })

  it('allows the mail sign-in without encryption only as an own choice, with a warning', async () => {
    const field = (value: string) => ({ value, source: 'db' })
    mocks.getAdminSettings.mockResolvedValue({
      smtp: {
        host: field('mail.example.test'),
        port: field('25'),
        username: field('sender'),
        password: { value: '***', source: 'db', has_value: true },
        from: field('sender@example.test'),
        tls: field('starttls'),
        allow_unencrypted_auth: { value: 'false', source: 'default' },
      },
    })
    render(<AdminSystemTab />, { wrapper })

    const host = await screen.findByDisplayValue('mail.example.test')
    const form = within(host.closest('section')!)
    const name = 'Anmeldung ohne Verschlüsselung erlauben'
    expect(form.queryByRole('switch', { name })).not.toBeInTheDocument()

    await userEvent.selectOptions(form.getByDisplayValue('STARTTLS'), 'none')
    expect(form.getByRole('switch', { name })).toHaveAttribute('aria-checked', 'false')
    expect(form.getByText(/meldet sich Skadia nicht am Mailserver an/)).toBeInTheDocument()
    expect(form.getByRole('button', { name: 'Test-E-Mail senden' })).toBeDisabled()

    await userEvent.click(form.getByRole('switch', { name }))
    const warning = /werden ohne Verschlüsselung übertragen/
    expect(form.getByText(warning)).toBeInTheDocument()
    expect(form.getByRole('button', { name: 'Test-E-Mail senden' })).toBeEnabled()

    // The choice stays, but the warning only shows when the password really is sent readably.
    await userEvent.selectOptions(form.getByDisplayValue('Keine Verschlüsselung'), 'starttls')
    expect(form.getByRole('switch', { name })).toHaveAttribute('aria-checked', 'true')
    expect(form.queryByText(warning)).not.toBeInTheDocument()
    await userEvent.selectOptions(form.getByDisplayValue('STARTTLS'), 'none')
    expect(form.getByText(warning)).toBeInTheDocument()
    await userEvent.clear(host)
    await userEvent.type(host, 'localhost')
    expect(form.queryByText(warning)).not.toBeInTheDocument()
    await userEvent.clear(host)
    await userEvent.type(host, 'mail.example.test')
    const user = form.getByDisplayValue('sender')
    await userEvent.clear(user)
    expect(form.queryByText(warning)).not.toBeInTheDocument()
    await userEvent.type(user, 'sender')

    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledWith(
      expect.objectContaining({ 'smtp.tls': 'none', 'smtp.allow_unencrypted_auth': 'true' }),
    )
  })

  it('keeps locked social login fields disabled', async () => {
    mocks.getAdminSettings.mockResolvedValue({
      social: {
        strava_client_id: { value: 'example-client', source: 'env', locked: true },
        strava_client_secret: { value: '', source: 'env', locked: true, has_value: true },
      },
    })
    render(<AdminSystemTab />, { wrapper })

    const provider = await screen.findByRole('button', { name: /^Strava/ })
    expect(screen.queryByPlaceholderText('Client ID')).not.toBeInTheDocument()
    await userEvent.click(provider)
    expect(screen.getByDisplayValue('example-client')).toBeDisabled()
    expect(screen.getByPlaceholderText('Client Secret')).toHaveValue('***')
    expect(screen.getByPlaceholderText('Client Secret')).toBeDisabled()
  })

  it.each(['toggle', 'reset'] as const)('confirms disabling compression through %s before saving', async action => {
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

    const requestDisable = () =>
      userEvent.click(
        action === 'toggle' ? compression : form.getByRole('button', { name: 'Auf Standard zurücksetzen' }),
      )

    await requestDisable()
    expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
    await userEvent.click(form.getByRole('button', { name: 'Abbrechen' }))
    expect(compression).toHaveAttribute('aria-checked', 'true')

    await requestDisable()
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(compression).toHaveAttribute('aria-checked', 'false')
    expect(mocks.putAdminSettings).not.toHaveBeenCalled()
    await userEvent.click(form.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)
    expect(mocks.putAdminSettings).toHaveBeenCalledWith(expect.objectContaining({ 'timescale.compression': 'false' }))
  })

  it('cannot disable compression by saving while reset confirmation is unresolved or cancelled', async () => {
    mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'true', source: 'db' } } })
    render(<AdminSystemTab />, { wrapper })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(form.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    expect(compression).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings.mock.lastCall?.[0]).not.toHaveProperty(['timescale.compression'])

    await userEvent.click(form.getByRole('button', { name: 'Abbrechen' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings.mock.lastCall?.[0]).not.toHaveProperty(['timescale.compression'])
  })

  it.each(['toggle', 'reset'] as const)(
    'confirms %s after submitting compression enablement before settings refetch completes',
    async action => {
      let finishRefetch!: () => void
      const refetch = new Promise<void>(resolve => {
        finishRefetch = resolve
      })
      const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
      mocks.getAdminSettings.mockResolvedValueOnce(disabled).mockReturnValue(refetch.then(() => disabled))
      render(<AdminSystemTab />, { wrapper })

      const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
      const form = within(compression.closest('section')!)
      await userEvent.click(compression)
      await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2))
      expect(mocks.putAdminSettings).toHaveBeenCalledWith(expect.objectContaining({ 'timescale.compression': 'true' }))
      await userEvent.click(
        action === 'toggle' ? compression : form.getByRole('button', { name: 'Auf Standard zurücksetzen' }),
      )
      expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
      expect(compression).toHaveAttribute('aria-checked', 'true')
      await userEvent.click(form.getByRole('button', { name: 'Abbrechen' }))
      expect(compression).toHaveAttribute('aria-checked', 'true')
      await act(async () => finishRefetch())
    },
  )

  it.each(['toggle', 'reset'] as const)('renews %s consent after a later server activation', async action => {
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValueOnce(enabled).mockResolvedValue(disabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(disabled))
    expect(compression).toHaveAttribute('aria-checked', 'false')

    // Another session starts a new activation after the previous disablement.
    mocks.getAdminSettings.mockResolvedValue(enabled)
    await act(async () => qc.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }))
    await waitFor(() => expect(compression).toHaveAttribute('aria-checked', 'true'))
    await userEvent.click(
      action === 'toggle' ? compression : form.getByRole('button', { name: 'Auf Standard zurücksetzen' }),
    )
    expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
    expect(compression).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'false' }),
    )
  })

  it('does not resubmit a pending disablement for a repeated reset', async () => {
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValue(enabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2))
    mocks.getAdminSettings.mockResolvedValue({ ...enabled, _meta: { storage_backend: 'local' } })
    await act(async () => qc.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }))
    await waitFor(() => expect(compression).toHaveAttribute('aria-checked', 'false'))
    await userEvent.click(form.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
    expect(compression).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings.mock.lastCall?.[0]).not.toHaveProperty(['timescale.compression'])
  })

  it.each([false, true])('can reverse an accepted compression change while the stored value is %s', async initial => {
    const stored = { timescale: { compression: { value: String(initial), source: 'db' } } }
    const changed = { timescale: { compression: { value: String(!initial), source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValue(stored)
    mocks.putAdminSettings.mockResolvedValue({ status: 'settings_updated', changed: ['timescale.compression'] })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    if (initial) await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2))
    expect(await form.findByRole('button', { name: 'Speichern' })).toBeEnabled()
    expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(stored)
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': String(!initial) }),
    )
    expect(compression).toHaveAttribute('aria-checked', String(!initial))

    await userEvent.click(compression)
    if (!initial) await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(compression).toHaveAttribute('aria-checked', String(initial))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)

    mocks.getAdminSettings.mockResolvedValue(changed)
    await act(async () => qc.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }))
    expect(compression).toHaveAttribute('aria-checked', String(initial))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': String(initial) }),
    )
  })

  it('retains a confirmed disable draft when a successful response omits compression', async () => {
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValueOnce(disabled).mockResolvedValue(enabled)
    mocks.putAdminSettings.mockResolvedValueOnce({ status: 'settings_updated', changed: ['timescale.compression'] })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(enabled))
    await waitFor(() => expect(form.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'true' }),
    )

    mocks.addToast.mockClear()
    mocks.putAdminSettings.mockResolvedValueOnce({ status: 'settings_updated', changed: [] })
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(compression).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(3))
    await waitFor(() => expect(form.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(enabled)
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'false' }),
    )
    expect.soft(compression).toHaveAttribute('aria-checked', 'false')
    expect.soft(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
  })

  it('clears a no-op compression draft once refreshed settings show its target', async () => {
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValueOnce(enabled).mockResolvedValue(disabled)
    mocks.putAdminSettings.mockResolvedValue({ status: 'settings_updated', changed: [] })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(disabled))
    await waitFor(() => expect(form.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    expect(compression).toHaveAttribute('aria-checked', 'false')
    expect(form.queryByRole('status')).not.toBeInTheDocument()

    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith({
      'hotfolder.mode': 'disabled',
      'library.sync_enabled': 'false',
      'library.sync_auto_import': 'false',
    })
  })

  it('keeps an explicit reversal pending without blocking a hotfolder change', async () => {
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValue(disabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2))
    expect(await form.findByRole('button', { name: 'Speichern' })).toBeEnabled()
    expect(compression).toHaveAttribute('aria-checked', 'true')
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)

    await userEvent.click(form.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(form.getByRole('status')).toHaveTextContent('Wartet')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(1)

    await userEvent.selectOptions(form.getByRole('combobox'), 'admin-only')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith({
      'hotfolder.mode': 'admin-only',
      'library.sync_enabled': 'false',
      'library.sync_auto_import': 'false',
    })
    expect(form.getByRole('status')).toHaveTextContent('Wartet')

    mocks.getAdminSettings.mockResolvedValue(enabled)
    await act(async () => qc.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }))
    await waitFor(() => expect(form.queryByRole('status')).not.toBeInTheDocument())
    expect(compression).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(3)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'false' }),
    )
  })

  it('keeps an enablement retryable after a rejected response but still confirms a reversal', async () => {
    mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'false', source: 'db' } } })
    mocks.putAdminSettings.mockRejectedValueOnce(new Error('Connection interrupted'))
    render(<AdminSystemTab />, { wrapper })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(compression).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(compression)
    expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
    await userEvent.click(form.getByRole('button', { name: 'Abbrechen' }))
    await userEvent.click(await form.findByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'true' }),
    )
  })

  it.each([false, true])(
    'handles a definitive validation rejection with a prior uncertain enablement: %s',
    async alreadyUncertain => {
      const { putAdminSettings } = await vi.importActual<typeof import('@/api/adminSettings')>('@/api/adminSettings')
      const request = vi
        .spyOn(globalThis, 'fetch')
        .mockResolvedValueOnce(Response.json({ error: 'invalid_request' }, { status: 400 }))
      try {
        mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'false', source: 'db' } } })
        if (alreadyUncertain) mocks.putAdminSettings.mockRejectedValueOnce(new Error('Connection interrupted'))
        mocks.putAdminSettings.mockImplementationOnce(putAdminSettings)
        render(<AdminSystemTab />, { wrapper })

        const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
        const form = within(compression.closest('section')!)
        await userEvent.click(compression)
        if (alreadyUncertain) await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
        await userEvent.click(await form.findByRole('button', { name: 'Speichern' }))
        expect(request).toHaveBeenCalledTimes(1)
        expect(await form.findByRole('button', { name: 'Speichern' })).toBeEnabled()
        expect(compression).toHaveAttribute('aria-checked', 'true')

        await userEvent.click(compression)
        if (alreadyUncertain) {
          expect(form.getByRole('button', { name: 'Ja, deaktivieren' })).toBeInTheDocument()
          expect(compression).toHaveAttribute('aria-checked', 'true')
        } else {
          expect(form.queryByRole('button', { name: 'Ja, deaktivieren' })).not.toBeInTheDocument()
          expect(compression).toHaveAttribute('aria-checked', 'false')
        }
      } finally {
        request.mockRestore()
      }
    },
  )

  it('requires consent to reverse enablement while its save is still in flight', async () => {
    let finishSave!: () => void
    mocks.putAdminSettings.mockReturnValue(
      new Promise<{ status: string; changed: string[] }>(resolve => {
        finishSave = () => resolve({ status: 'settings_updated', changed: ['timescale.compression'] })
      }),
    )
    mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'false', source: 'db' } } })
    render(<AdminSystemTab />, { wrapper })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await userEvent.click(compression)
    expect(form.getByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).toBeInTheDocument()
    expect(compression).toHaveAttribute('aria-checked', 'true')
    await act(async () => finishSave())
  })

  it.each(['default', 'db'] as const)(
    'resets already disabled compression from %s without confirmation',
    async source => {
      mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'false', source } } })
      render(<AdminSystemTab />, { wrapper })

      const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
      const form = within(compression.closest('section')!)
      await userEvent.click(form.getByRole('button', { name: 'Auf Standard zurücksetzen' }))
      expect(compression).toHaveAttribute('aria-checked', 'false')
      expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
      await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
      expect(mocks.putAdminSettings.mock.lastCall?.[0]).not.toHaveProperty(['timescale.compression'])
    },
  )

  it.each(['toggle', 'reset'] as const)(
    'discards unsaved compression enablement through %s without confirmation',
    async action => {
      mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'false', source: 'db' } } })
      render(<AdminSystemTab />, { wrapper })

      const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
      const form = within(compression.closest('section')!)
      await userEvent.click(compression)
      expect(compression).toHaveAttribute('aria-checked', 'true')
      await userEvent.click(
        action === 'toggle' ? compression : form.getByRole('button', { name: 'Auf Standard zurücksetzen' }),
      )
      expect(compression).toHaveAttribute('aria-checked', 'false')
      expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
      await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
      expect(mocks.putAdminSettings.mock.lastCall?.[0]).not.toHaveProperty(['timescale.compression'])
    },
  )

  it('omits compression from an unrelated save after remounting with a cached pending snapshot', async () => {
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValue(disabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const view = render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    await userEvent.click(compression)
    await userEvent.click(within(compression.closest('section')!).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'true' }),
    )

    // Leaving and returning to the tab keeps the fresh query cache, not the section's local state.
    view.rerender(<></>)
    mocks.getAdminSettings.mockResolvedValue({ timescale: { compression: { value: 'true', source: 'db' } } })
    view.rerender(<AdminSystemTab />)
    const remounted = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    expect(remounted).toHaveAttribute('aria-checked', 'false')
    expect(mocks.getAdminSettings).toHaveBeenCalledTimes(2)
    const form = within(remounted.closest('section')!)
    await userEvent.selectOptions(form.getByRole('combobox'), 'admin-only')
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith({
      'hotfolder.mode': 'admin-only',
      'library.sync_enabled': 'false',
      'library.sync_auto_import': 'false',
    })
  })

  it('preserves confirmed unsaved disablement when an in-flight enable publishes its snapshot', async () => {
    let finishSave!: () => void
    mocks.putAdminSettings.mockReturnValueOnce(
      new Promise<{ status: string; changed: string[] }>(resolve => {
        finishSave = () => resolve({ status: 'settings_updated', changed: ['timescale.compression'] })
      }),
    )
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValueOnce(disabled).mockResolvedValue(enabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    expect(compression).toHaveAttribute('aria-checked', 'false')
    await act(async () => finishSave())
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(enabled))
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    expect(compression).toHaveAttribute('aria-checked', 'false')
    expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ 'timescale.compression': 'false' }),
    )
  })

  it('discards a new unsaved enablement without confirmation after a completed enable-disable cycle', async () => {
    const disabled = { timescale: { compression: { value: 'false', source: 'db' } } }
    const enabled = { timescale: { compression: { value: 'true', source: 'db' } } }
    mocks.getAdminSettings.mockResolvedValueOnce(disabled).mockResolvedValueOnce(enabled).mockResolvedValue(disabled)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<AdminSystemTab />, {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })

    const compression = await screen.findByRole('switch', { name: 'TimescaleDB-Kompression aktivieren' })
    const form = within(compression.closest('section')!)
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(enabled))
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    await userEvent.click(compression)
    await userEvent.click(form.getByRole('button', { name: 'Ja, deaktivieren' }))
    await userEvent.click(form.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(qc.getQueryData(ADMIN_SETTINGS_KEY)).toEqual(disabled))
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    expect(compression).toHaveAttribute('aria-checked', 'false')

    await userEvent.click(compression)
    expect(compression).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(compression)
    expect(compression).toHaveAttribute('aria-checked', 'false')
    expect(form.queryByText(/Dekomprimierung kann bei großen Datenmengen sehr lange dauern/)).not.toBeInTheDocument()
    expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2)
  })
})
