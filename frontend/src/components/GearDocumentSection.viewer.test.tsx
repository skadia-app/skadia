import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { StrictMode, Suspense, useEffect } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import GearDocumentSection from './GearDocumentSection'
import ErrorBoundary from '@/components/ErrorBoundary'
import { deleteGearDocument, downloadGearDocument, fetchGearDocuments } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { pdfjsLegacyWorker, resolvePdfjsDist } from '../../vite-plugins/pdfjsAssets'

// These tests run the real viewer library (react-pdf with the pdf.js worker
// from node_modules), inside the same page-level boundaries as the app, in
// strict mode like the dev server.

vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'owner' }))
vi.mock('@/api/gear', () => ({
  fetchGearDocuments: vi.fn(),
  uploadGearDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
  downloadGearDocument: vi.fn(),
}))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/lib/pdfjsAssets', async importOriginal => {
  const original = await importOriginal<typeof import('@/lib/pdfjsAssets')>()
  return {
    ...original,
    // The worker the production build ships: the legacy build of the pdfjs-dist copy that react-pdf imports.
    pdfjsWorkerSrc: () => pdfjsLegacyWorker(resolvePdfjsDist(process.cwd()).dir),
  }
})

// Passes everything through to the real viewer. A canvas that cannot be
// painted is not reproducible in jsdom without unhandled pdf.js rejections, so
// a test can make pages report the render error the viewer would raise.
const renderFailure = vi.hoisted(() => ({ value: false }))
vi.mock('react-pdf', async importOriginal => {
  const original = await importOriginal<typeof import('react-pdf')>()
  const RealPage = original.Page
  return {
    ...original,
    Page: (props: React.ComponentProps<typeof RealPage>) => {
      const { onRenderError } = props
      useEffect(() => {
        if (renderFailure.value) onRenderError?.(new Error('canvas could not be painted'))
      }, [onRenderError])
      return renderFailure.value ? null : <RealPage {...props} />
    },
  }
})

URL.createObjectURL = vi.fn(() => 'blob:test')
URL.revokeObjectURL = vi.fn()

const VALID_PDF =
  '%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n' +
  '2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n' +
  '3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n' +
  'xref\n0 4\n0000000000 65535 f \n0000000009 00000 n \n0000000058 00000 n \n0000000115 00000 n \n' +
  'trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n186\n%%EOF\n'

const TWO_PAGE_PDF =
  '%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n' +
  '2 0 obj\n<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>\nendobj\n' +
  '3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n' +
  '4 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n' +
  'trailer\n<< /Size 5 /Root 1 0 R >>\n%%EOF\n'

function pdfBlob(source: string): Promise<Blob> {
  return Promise.resolve(new Blob([source], { type: 'application/pdf' }))
}

// react-pdf shows the canvas only once the page has been drawn.
function renderedCanvas(): HTMLCanvasElement | null {
  const canvas = document.querySelector<HTMLCanvasElement>('.react-pdf__Page__canvas')
  return canvas && canvas.style.visibility !== 'hidden' ? canvas : null
}

function receipt(): GearDocument {
  return {
    id: 'doc-1',
    gear_id: 'gear-1',
    component_id: null,
    service_event_id: null,
    doc_type: 'receipt',
    title: null,
    original_filename: 'receipt.pdf',
    content_type: 'application/pdf',
    file_size_bytes: 1024,
    file_hash: 'hash',
    processing_status: 'processed',
    created_at: '2026-05-11T00:00:00Z',
  }
}

let fallbackRenders = 0
function CountingFallback() {
  fallbackRenders += 1
  return <div>page-level fallback</div>
}

function renderApp() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <StrictMode>
      <QueryClientProvider client={client}>
        <ErrorBoundary>
          <Suspense fallback={<CountingFallback />}>
            <GearDocumentSection gearId="gear-1" />
          </Suspense>
        </ErrorBoundary>
      </QueryClientProvider>
    </StrictMode>,
  )
}

const FAILURE_TEXT = /Die Vorschau konnte nicht geladen werden/

async function openReceipt(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByText('receipt.pdf'))
}

// Clicks the preview's delete button, confirms in the dialog and returns the deleted id.
async function deleteFromPreview(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: 'Löschen' }))
  const buttons = await screen.findAllByRole('button', { name: 'Löschen' })
  await user.click(buttons[buttons.length - 1])
  await waitFor(() => expect(deleteGearDocument).toHaveBeenCalled())
  return vi.mocked(deleteGearDocument).mock.calls[0][0]
}

describe('GearDocumentSection preview with the real viewer', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    fallbackRenders = 0
    vi.mocked(downloadGearDocument).mockReset()
    vi.mocked(deleteGearDocument).mockReset()
    vi.mocked(deleteGearDocument).mockResolvedValue(undefined)
    vi.mocked(fetchGearDocuments).mockResolvedValue([receipt()])
  })

  afterEach(() => {
    renderFailure.value = false
    vi.restoreAllMocks()
  })

  it('loads a PDF once, without handing the page to the page-level boundaries', async () => {
    const user = userEvent.setup()
    vi.mocked(downloadGearDocument).mockImplementation(() => pdfBlob(VALID_PDF))
    renderApp()

    await openReceipt(user)
    await waitFor(() => expect(renderedCanvas()).not.toBeNull(), { timeout: 5000 })
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    // Strict mode runs the download effect twice on mount, and nothing more.
    const downloads = vi.mocked(downloadGearDocument).mock.calls.length
    expect(downloads).toBeLessThanOrEqual(2)
    await new Promise(resolve => setTimeout(resolve, 100))
    expect(vi.mocked(downloadGearDocument)).toHaveBeenCalledTimes(downloads)
    expect(fallbackRenders).toBe(0)
  })

  it('keeps a document that cannot be rendered deletable', async () => {
    const user = userEvent.setup()
    vi.mocked(downloadGearDocument).mockImplementation(() => pdfBlob('this is not a pdf'))
    renderApp()

    await openReceipt(user)

    expect(await screen.findByText(FAILURE_TEXT, {}, { timeout: 5000 })).toBeInTheDocument()
    expect(screen.queryByText('Fehler beim Laden dieser Ansicht')).not.toBeInTheDocument()
    expect(fallbackRenders).toBe(0)
    expect(await deleteFromPreview(user)).toBe('doc-1')
  })

  it('says so when the download fails and still offers the delete action', async () => {
    const user = userEvent.setup()
    vi.mocked(downloadGearDocument).mockRejectedValue(new Error('Download failed: 500'))
    renderApp()

    await openReceipt(user)

    expect(await screen.findByRole('alert')).toHaveTextContent('Die Vorschau konnte nicht geladen werden')
    expect(await deleteFromPreview(user)).toBe('doc-1')
  })

  it('says so when the downloaded file cannot be read', async () => {
    const user = userEvent.setup()
    vi.mocked(downloadGearDocument).mockImplementation(() => pdfBlob(VALID_PDF))
    vi.spyOn(FileReader.prototype, 'readAsArrayBuffer').mockImplementation(function (this: FileReader) {
      queueMicrotask(() => this.onerror?.({ target: { error: new DOMException('unreadable') } } as never))
    })
    renderApp()

    await openReceipt(user)

    expect(await screen.findByText(FAILURE_TEXT, {}, { timeout: 5000 })).toBeInTheDocument()
    expect(screen.queryByText('Loading PDF…')).not.toBeInTheDocument()
  })

  it('says so when a page cannot be drawn and recovers on the next page', async () => {
    const user = userEvent.setup()
    vi.mocked(downloadGearDocument).mockImplementation(() => pdfBlob(TWO_PAGE_PDF))
    renderFailure.value = true
    renderApp()

    await openReceipt(user)
    expect(await screen.findByText(FAILURE_TEXT, {}, { timeout: 5000 })).toBeInTheDocument()

    renderFailure.value = false
    await user.click(await screen.findByRole('button', { name: '›' }))
    await waitFor(() => expect(renderedCanvas()).not.toBeNull(), { timeout: 5000 })
    expect(screen.queryByText(FAILURE_TEXT)).not.toBeInTheDocument()
  })

  it('says so when an image cannot be decoded', async () => {
    const user = userEvent.setup()
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      { ...receipt(), original_filename: 'receipt.png', content_type: 'image/png' },
    ])
    vi.mocked(downloadGearDocument).mockResolvedValue(new Blob(['not an image'], { type: 'image/png' }))
    renderApp()

    await user.click(await screen.findByText('receipt.png'))
    fireEvent.error(await screen.findByRole('img', { name: 'receipt.png' }))

    expect(await screen.findByText(FAILURE_TEXT)).toBeInTheDocument()
    expect(screen.queryByRole('img', { name: 'receipt.png' })).not.toBeInTheDocument()
  })
})
