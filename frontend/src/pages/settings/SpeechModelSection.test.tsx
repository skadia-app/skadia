import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AdminSpeechStatus } from '@/api/speech'
import { i18n } from '@/i18n/i18n'
import { SpeechModelSection } from './SpeechModelSection'

const mocks = vi.hoisted(() => ({
  getAdminSpeech: vi.fn(),
  prepareSpeech: vi.fn(),
  putAdminSettings: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/speech', async original => ({
  ...(await original<typeof import('@/api/speech')>()),
  getAdminSpeech: mocks.getAdminSpeech,
  prepareSpeech: mocks.prepareSpeech,
}))
vi.mock('@/api/adminSettings', () => ({ putAdminSettings: mocks.putAdminSettings }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

function show(status: Partial<AdminSpeechStatus>) {
  mocks.getAdminSpeech.mockResolvedValue({
    model: 'nano',
    state: 'ready',
    present: 0,
    size: 0,
    installed: {},
    ...status,
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = (key: string) => (
    <QueryClientProvider client={client}>
      <SpeechModelSection key={key} />
    </QueryClientProvider>
  )
  const { rerender } = render(view('first'))
  return { reopen: () => rerender(view('second')) }
}

describe('SpeechModelSection', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('de')
  })

  it('marks the chosen model and the ones on the server', async () => {
    show({ installed: { large: 5 } })
    expect(await screen.findByRole('radio', { name: /^Nano/ })).toBeChecked()
    expect(screen.getByRole('radio', { name: /^Groß Geladen/ })).not.toBeChecked()
    expect(screen.getAllByText('Geladen')).toHaveLength(1)
    expect(screen.getByText('Das Modell ist bereit.')).toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it('saves a choice and asks for the new state', async () => {
    mocks.putAdminSettings.mockResolvedValue({ status: 'settings_updated', changed: ['speech.model'] })
    show({ model: 'off', state: 'off' })
    const nano = await screen.findByRole('radio', { name: /^Nano/ })
    mocks.getAdminSpeech.mockResolvedValue({
      model: 'nano',
      state: 'loading',
      present: 1024,
      size: 4096,
      installed: {},
    })
    await userEvent.click(nano)
    expect(mocks.putAdminSettings).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledWith({ 'speech.model': 'nano' })
    const progress = await screen.findByRole('progressbar', { name: 'Fortschritt des Downloads' })
    expect(progress).toHaveAttribute('aria-valuetext', 'Das Modell wird geladen: 1 KB von 4 KB.')
    expect(nano).toBeChecked()
    await waitFor(() => expect(screen.queryByRole('button')).not.toBeInTheDocument())
  })

  it('keeps a model selected while another one is being saved', async () => {
    let saved = () => {}
    mocks.putAdminSettings.mockReturnValueOnce(new Promise<void>(resolve => (saved = resolve)))
    show({ model: 'off', state: 'off' })
    await userEvent.click(await screen.findByRole('radio', { name: /^Nano/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    await userEvent.click(screen.getByRole('radio', { name: /^Groß/ }))
    expect(screen.getByRole('button', { name: 'Übernehmen' })).toBeDisabled()
    mocks.getAdminSpeech.mockResolvedValue({ model: 'nano', state: 'ready', present: 0, size: 0, installed: {} })
    saved()
    expect(await screen.findByText('Das Modell ist bereit.')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Übernehmen' })).toBeEnabled())
    expect(screen.getByRole('radio', { name: /^Groß/ })).toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith({ 'speech.model': 'large' })
  })

  it('saves the latest choice last when the section was closed while saving', async () => {
    let saved = () => {}
    mocks.putAdminSettings.mockReturnValueOnce(new Promise<void>(resolve => (saved = resolve)))
    const { reopen } = show({ model: 'off', state: 'off' })
    await userEvent.click(await screen.findByRole('radio', { name: /^Nano/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    reopen()
    await userEvent.click(await screen.findByRole('radio', { name: /^Groß/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    expect(mocks.putAdminSettings).toHaveBeenCalledExactlyOnceWith({ 'speech.model': 'nano' })
    saved()
    await waitFor(() => expect(mocks.putAdminSettings).toHaveBeenCalledTimes(2))
    expect(mocks.putAdminSettings).toHaveBeenLastCalledWith({ 'speech.model': 'large' })
  })

  it('keeps the choice for another try when saving fails', async () => {
    mocks.putAdminSettings.mockRejectedValue(new Error('network'))
    show({})
    await userEvent.click(await screen.findByRole('radio', { name: /^Groß/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Übernehmen' }))
    await waitFor(() => expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(screen.getByRole('radio', { name: /^Groß/ })).toBeChecked()
    expect(screen.getByRole('button', { name: 'Übernehmen' })).toBeEnabled()
  })

  it('offers no download for a broken model', async () => {
    show({ state: 'failed', reason: 'runtime' })
    expect(await screen.findByText('Das Modell ist gestört: Modellfehler.')).toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it.each([
    [{ state: 'failed', reason: 'space' }, 'Das Modell ist gestört: Zu wenig Speicherplatz.'],
    [{ state: 'failed', reason: 'raw error' }, 'Das Modell ist gestört: Unbekannter Grund.'],
    [{ state: 'missing' }, 'Das Modell ist noch nicht auf dem Server.'],
  ] as const)('explains %o and offers the download', async (status, text) => {
    mocks.prepareSpeech.mockResolvedValue({ state: 'loading', present: 0, size: 1 })
    show(status)
    expect(await screen.findByText(text)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Modell laden' }))
    expect(mocks.prepareSpeech).toHaveBeenCalledOnce()
  })

  it('says that downloaded files are being checked', async () => {
    show({ state: 'loading', present: 7, size: 7 })
    expect(await screen.findByText('Das Modell wird geprüft.')).toBeInTheDocument()
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  })

  it('says when the service does not know the model', async () => {
    show({ state: 'unavailable' })
    expect(await screen.findByText(/kennt dieses Modell noch nicht/)).toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })
})
