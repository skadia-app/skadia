import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import type { EnrichmentSettings } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { SUPPORTED_LANGUAGES } from '@/i18n/languages'
import OcrPromptsSection from './OcrPromptsSection'

vi.mock('@/api/enrichment', () => ({
  fetchEnrichmentSettings: vi.fn(),
  updateEnrichmentSettings: vi.fn(),
}))

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <OcrPromptsSection />
    </QueryClientProvider>,
  )
}

describe('OcrPromptsSection', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    const initialSettings = {
      ocr_invoice_prompt: 'Invoice instruction',
      ocr_gear_prompt: 'Gear instruction',
    } as EnrichmentSettings
    vi.mocked(fetchEnrichmentSettings).mockResolvedValue(initialSettings)
    vi.mocked(updateEnrichmentSettings).mockImplementation(async patch => ({ ...initialSettings, ...patch }))
  })

  it('renders the two saved prompts and saves only the edited prompt on blur', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    const invoice = screen.getByRole('textbox', { name: 'Rechnungen' })
    expect(invoice).toHaveValue('Invoice instruction')
    expect(screen.getByRole('textbox', { name: 'Gear-Dokumente' })).toHaveValue('Gear instruction')
    await user.clear(invoice)
    await user.type(invoice, 'New instruction')
    expect(updateEnrichmentSettings).not.toHaveBeenCalled()
    await user.tab()
    await waitFor(() =>
      expect(updateEnrichmentSettings).toHaveBeenCalledExactlyOnceWith({ ocr_invoice_prompt: 'New instruction' }),
    )
    expect(invoice).toHaveValue('New instruction')
    expect(screen.getByRole('textbox', { name: 'Gear-Dokumente' })).toHaveValue('Gear instruction')
  })

  it('restores the default prompt and removes its reset button', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    await user.click(
      within(screen.getByRole('group', { name: 'Gear-Dokumente' })).getByRole('button', {
        name: 'Auf Standard zurücksetzen',
      }),
    )
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Gear-Dokumente' })).toHaveValue(''))
    expect(updateEnrichmentSettings).toHaveBeenCalledExactlyOnceWith({ ocr_gear_prompt: null })
    expect(
      within(screen.getByRole('group', { name: 'Gear-Dokumente' })).queryByRole('button', {
        name: 'Auf Standard zurücksetzen',
      }),
    ).not.toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Rechnungen' })).toHaveValue('Invoice instruction')
  })

  it.each(SUPPORTED_LANGUAGES)('names each prompt by its visible heading in %s', async language => {
    await i18n.changeLanguage(language)
    renderSection()
    const invoice = await screen.findByRole('textbox', { name: i18n.t('llmSettings.ocr.invoice') })
    const gear = screen.getByRole('textbox', { name: i18n.t('llmSettings.ocr.gearDocuments') })
    expect(invoice).toHaveValue('Invoice instruction')
    expect(gear).toHaveValue('Gear instruction')
    expect(invoice).toHaveAttribute('placeholder', i18n.t('llmSettings.ocr.placeholder'))
    expect(gear).toHaveAttribute('placeholder', i18n.t('llmSettings.ocr.placeholder'))
  })

  it('clears a reverted draft on blur so a later reset is reflected in the input', async () => {
    const user = userEvent.setup()
    renderSection()
    const invoice = await screen.findByRole('textbox', { name: 'Rechnungen' })
    await user.type(invoice, ' extra')
    await user.clear(invoice)
    await user.type(invoice, 'Invoice instruction')
    await user.tab()
    expect(updateEnrichmentSettings).not.toHaveBeenCalled()

    await user.click(
      within(screen.getByRole('group', { name: 'Rechnungen' })).getByRole('button', {
        name: 'Auf Standard zurücksetzen',
      }),
    )
    await waitFor(() => expect(invoice).toHaveValue(''))
    expect(updateEnrichmentSettings).toHaveBeenCalledExactlyOnceWith({ ocr_invoice_prompt: null })
  })

  it('leaves an unchanged prompt alone when focus moves away', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    await user.click(screen.getByRole('textbox', { name: 'Rechnungen' }))
    await user.tab()
    expect(updateEnrichmentSettings).not.toHaveBeenCalled()
  })
})
