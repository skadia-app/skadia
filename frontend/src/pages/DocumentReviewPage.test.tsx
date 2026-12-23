import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { i18n } from '@/i18n/i18n'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const mocks = vi.hoisted(() => ({
  fetchPendingReviewGear: vi.fn(),
  downloadGearDocumentFile: vi.fn(),
  triggerBlobDownload: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/documents', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/documents')>()),
  fetchPendingReviewGear: mocks.fetchPendingReviewGear,
}))
vi.mock('@/api/gear', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/gear')>()),
  downloadGearDocumentFile: mocks.downloadGearDocumentFile,
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))
vi.mock('@/lib/utils', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/utils')>()),
  triggerBlobDownload: mocks.triggerBlobDownload,
}))

import DocumentReviewPage from './DocumentReviewPage'

// Synthetic fixture.
const PENDING_ITEM = {
  id: 'gear-1',
  name: 'Synthetic bike',
  type: 'bike',
  review_status: 'pending_review',
  source_document_id: 'doc-1',
}

function fakeTab() {
  return { opener: {} as unknown, location: { href: '' }, close: vi.fn() }
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nextProvider i18n={i18n}>
        <DocumentReviewPage />
      </I18nextProvider>
    </QueryClientProvider>,
  )
}

async function clickShowSource() {
  fireEvent.click(await screen.findByRole('button', { name: 'Show source document' }))
}

describe('DocumentReviewPage', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mocks.fetchPendingReviewGear.mockResolvedValue([PENDING_ITEM])
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:synthetic')
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    vi.clearAllMocks()
  })

  it('shows the price the document stated in its currency', async () => {
    mocks.fetchPendingReviewGear.mockResolvedValue([{ ...PENDING_ITEM, purchase_price: 1299.5, currency: 'CHF' }])
    renderPage()
    expect(await screen.findByText(/CHF\s1,299\.50/)).toBeInTheDocument()
  })

  it('fetches the source document by its id and shows a PDF in the opened tab', async () => {
    const tab = fakeTab()
    vi.spyOn(window, 'open').mockReturnValue(tab as unknown as Window)
    mocks.downloadGearDocumentFile.mockResolvedValue({
      blob: new Blob(['%PDF-'], { type: 'application/pdf' }),
      filename: 'synthetic.pdf',
    })
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(tab.location.href).toBe('blob:synthetic'))
    expect(mocks.downloadGearDocumentFile).toHaveBeenCalledWith('doc-1')
    expect(window.open).toHaveBeenCalledTimes(1)
    expect(tab.opener).toBeNull()
    expect(tab.close).not.toHaveBeenCalled()
    expect(mocks.triggerBlobDownload).not.toHaveBeenCalled()
  })

  it('shows an image in the opened tab', async () => {
    const tab = fakeTab()
    vi.spyOn(window, 'open').mockReturnValue(tab as unknown as Window)
    mocks.downloadGearDocumentFile.mockResolvedValue({ blob: new Blob(['x'], { type: 'image/png' }) })
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(tab.location.href).toBe('blob:synthetic'))
    expect(mocks.triggerBlobDownload).not.toHaveBeenCalled()
  })

  it('saves the file under the server file name when the popup is blocked', async () => {
    vi.spyOn(window, 'open').mockReturnValue(null)
    mocks.downloadGearDocumentFile.mockResolvedValue({
      blob: new Blob(['%PDF-'], { type: 'application/pdf' }),
      filename: 'synthetic.pdf',
    })
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(mocks.triggerBlobDownload).toHaveBeenCalledWith(expect.any(Blob), 'synthetic.pdf'))
    expect(mocks.addToast).not.toHaveBeenCalled()
    expect(URL.createObjectURL).not.toHaveBeenCalled()
  })

  it('derives a file name from the type when the server sends none', async () => {
    vi.spyOn(window, 'open').mockReturnValue(null)
    mocks.downloadGearDocumentFile.mockResolvedValue({ blob: new Blob(['%PDF-'], { type: 'application/pdf' }) })
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(mocks.triggerBlobDownload).toHaveBeenCalledWith(expect.any(Blob), 'document.pdf'))
  })

  it('does not render a script-capable type inside the app origin', async () => {
    const tab = fakeTab()
    vi.spyOn(window, 'open').mockReturnValue(tab as unknown as Window)
    mocks.downloadGearDocumentFile.mockResolvedValue({
      blob: new Blob(['<script></script>'], { type: 'text/html' }),
      filename: 'synthetic.html',
    })
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(mocks.triggerBlobDownload).toHaveBeenCalledWith(expect.any(Blob), 'synthetic.html'))
    expect(tab.location.href).toBe('')
    expect(tab.close).toHaveBeenCalled()
  })

  it('closes the blank tab and reports the error when the download fails', async () => {
    const tab = fakeTab()
    vi.spyOn(window, 'open').mockReturnValue(tab as unknown as Window)
    mocks.downloadGearDocumentFile.mockRejectedValue(new Error('Download failed: 404'))
    renderPage()

    await clickShowSource()

    await waitFor(() => expect(mocks.addToast).toHaveBeenCalledTimes(1))
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'error', title: 'The source document could not be opened.' }),
    )
    expect(tab.close).toHaveBeenCalled()
  })

  it('keeps one object URL per document while the page is open and releases it on unmount', async () => {
    const firstTab = fakeTab()
    const secondTab = fakeTab()
    vi.spyOn(window, 'open')
      .mockReturnValueOnce(firstTab as unknown as Window)
      .mockReturnValueOnce(secondTab as unknown as Window)
    mocks.downloadGearDocumentFile.mockResolvedValue({ blob: new Blob(['%PDF-'], { type: 'application/pdf' }) })
    const { unmount } = renderPage()

    await clickShowSource()
    await waitFor(() => expect(firstTab.location.href).toBe('blob:synthetic'))
    await clickShowSource()
    await waitFor(() => expect(secondTab.location.href).toBe('blob:synthetic'))

    expect(URL.createObjectURL).toHaveBeenCalledTimes(1)
    expect(mocks.downloadGearDocumentFile).toHaveBeenCalledTimes(1)
    expect(URL.revokeObjectURL).not.toHaveBeenCalled()
    unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledTimes(1)
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:synthetic')
  })
})
