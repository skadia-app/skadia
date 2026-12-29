import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import type { EnrichmentSettings } from '@/api/types'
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

function field(name: string) {
  return screen.getByRole('heading', { name }).parentElement!
}

describe('OcrPromptsSection', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    vi.mocked(fetchEnrichmentSettings).mockResolvedValue({
      ocr_invoice_prompt: 'Invoice instruction',
      ocr_gear_prompt: 'Gear instruction',
    } as EnrichmentSettings)
    vi.mocked(updateEnrichmentSettings).mockImplementation(
      async patch =>
        ({
          ocr_invoice_prompt: 'Invoice instruction',
          ocr_gear_prompt: 'Gear instruction',
          ...patch,
        }) as EnrichmentSettings,
    )
  })

  it('renders the two saved prompts and saves only the edited prompt on blur', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    const invoice = within(field('Rechnungen')).getByRole('textbox')
    expect(invoice).toHaveValue('Invoice instruction')
    expect(within(field('Gear-Dokumente')).getByRole('textbox')).toHaveValue('Gear instruction')
    await user.clear(invoice)
    await user.type(invoice, 'New instruction')
    expect(updateEnrichmentSettings).not.toHaveBeenCalled()
    await user.tab()
    await waitFor(() =>
      expect(updateEnrichmentSettings).toHaveBeenCalledExactlyOnceWith({ ocr_invoice_prompt: 'New instruction' }),
    )
    expect(invoice).toHaveValue('New instruction')
    expect(within(field('Gear-Dokumente')).getByRole('textbox')).toHaveValue('Gear instruction')
  })

  it('restores the default prompt and removes its reset button', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    await user.click(within(field('Gear-Dokumente')).getByRole('button'))
    await waitFor(() => expect(within(field('Gear-Dokumente')).getByRole('textbox')).toHaveValue(''))
    expect(updateEnrichmentSettings).toHaveBeenCalledExactlyOnceWith({ ocr_gear_prompt: null })
    expect(within(field('Gear-Dokumente')).queryByRole('button')).not.toBeInTheDocument()
    expect(within(field('Rechnungen')).getByRole('textbox')).toHaveValue('Invoice instruction')
  })

  it('leaves an unchanged prompt alone when focus moves away', async () => {
    const user = userEvent.setup()
    renderSection()
    await screen.findByRole('heading', { name: 'OCR-Prompts' })
    await user.click(within(field('Rechnungen')).getByRole('textbox'))
    await user.tab()
    expect(updateEnrichmentSettings).not.toHaveBeenCalled()
  })
})
