import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import GearDocumentSection from './GearDocumentSection'
import { ApiError } from '@/api/client'
import { downloadGearDocument, fetchGearDocuments, uploadGearDocument } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { i18n } from '@/i18n/i18n'

vi.mock('@/providers/UserProvider', () => ({ useAccountCurrency: () => undefined, useCurrentUserId: () => 'owner' }))
vi.mock('@/api/gear', () => ({
  fetchGearDocuments: vi.fn(() => Promise.resolve([])),
  uploadGearDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
  downloadGearDocument: vi.fn(() => Promise.resolve(new Blob(['%PDF-1.4'], { type: 'application/pdf' }))),
}))

const toastMock = vi.hoisted(() => ({ addToast: vi.fn() }))
vi.mock('@/lib/toast', () => ({
  useToast: () => toastMock,
}))

// A loaded two-page document as pdf.js hands it to onLoadSuccess: enough of
// the API for rendering the pages for printing.
const pdfMock = vi.hoisted(() => {
  const renders: Array<{ page: number; width: number; height: number; intent: string; annotationMode: unknown }> = []
  // Pages whose rendering was cancelled.
  const cancels: number[] = []
  let failPage: number | null = null
  // While set, rendering waits for it (to act during the preparation); a
  // function gives each page its own gate.
  let renderGate: Promise<void> | ((page: number) => Promise<void>) | null = null
  const document = {
    numPages: 2,
    getPage: async (page: number) => ({
      getViewport: ({ scale }: { scale: number }) => ({ width: 595 * scale, height: 842 * scale }),
      render: (params: { canvas: HTMLCanvasElement; intent: string; annotationMode: unknown }) => {
        renders.push({
          page,
          width: params.canvas.width,
          height: params.canvas.height,
          intent: params.intent,
          annotationMode: params.annotationMode,
        })
        const gate = typeof renderGate === 'function' ? renderGate(page) : (renderGate ?? Promise.resolve())
        // Like pdf.js, a cancelled render stops at its next step, here the gate.
        let cancelled = false
        return {
          promise: gate.then(() => {
            if (cancelled) throw new Error('Rendering cancelled')
            if (page === failPage) throw new Error('broken page')
          }),
          cancel: () => {
            cancelled = true
            cancels.push(page)
          },
        }
      },
      cleanup: () => true,
    }),
  }
  return {
    pdfjs: { version: '0.0.1-test', GlobalWorkerOptions: { workerSrc: '' }, AnnotationMode: { ENABLE_STORAGE: 3 } },
    documentProps: [] as Array<{ file: unknown; options: unknown }>,
    broken: false,
    pageState: 'ready' as 'ready' | 'loading' | 'broken',
    document,
    renders,
    cancels,
    setFailPage: (page: number | null) => {
      failPage = page
    },
    setRenderGate: (gate: Promise<void> | ((page: number) => Promise<void>) | null) => {
      renderGate = gate
    },
  }
})

vi.mock('react-pdf', async () => {
  const { useEffect } = await vi.importActual<typeof import('react')>('react')
  return {
    pdfjs: pdfMock.pdfjs,
    Document: ({
      children,
      file,
      options,
      onLoadSuccess,
      suspense = true,
      error,
    }: {
      children: React.ReactNode
      file: unknown
      options: unknown
      suspense?: boolean
      error?: React.ReactNode
      onLoadSuccess?: (pdf: typeof pdfMock.document) => void
    }) => {
      pdfMock.documentProps.push({ file, options })
      useEffect(() => {
        onLoadSuccess?.(pdfMock.document)
      }, [file])
      if (pdfMock.broken) {
        // Like react-pdf, hand the failure to the error boundary by default.
        if (suspense) throw new Error('Invalid PDF structure.')
        return <>{error}</>
      }
      return <div data-testid="pdf-document">{children}</div>
    },
    Page: ({
      width,
      renderTextLayer,
      renderAnnotationLayer,
      loading = 'Loading page…',
      error = 'Failed to load the page.',
    }: {
      loading?: React.ReactNode
      error?: React.ReactNode
      width: number
      renderTextLayer: boolean
      renderAnnotationLayer: boolean
    }) =>
      // Like react-pdf, a page brings English texts of its own by default.
      pdfMock.pageState !== 'ready' ? (
        <>{pdfMock.pageState === 'loading' ? loading : error}</>
      ) : (
        <div
          data-testid="pdf-page"
          data-width={String(width)}
          data-text-layer={String(renderTextLayer)}
          data-annotation-layer={String(renderAnnotationLayer)}
        />
      ),
  }
})

function pdfBlob(name: string): Blob {
  return new Blob([`%PDF-1.4 ${name}`], { type: 'application/pdf' })
}

// jsdom has no object URLs and no canvas encoder.
HTMLCanvasElement.prototype.toBlob = function (callback: BlobCallback, type?: string) {
  callback(new Blob(['png'], { type: type ?? 'image/png' }))
}
let objectUrlCounter = 0
URL.createObjectURL = vi.fn(() => `blob:${window.location.origin}/test-${++objectUrlCounter}`)
URL.revokeObjectURL = vi.fn()

function renderSection(onShowCosts?: () => void) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <GearDocumentSection gearId="gear-1" onShowCosts={onShowCosts} />
    </QueryClientProvider>,
  )
}

describe('GearDocumentSection', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('sums documented amounts per currency and asks for the currency of a new one', async () => {
    const doc = (id: string, amount: number, currency?: string) =>
      ({
        id,
        title: id,
        content_type: 'application/pdf',
        doc_type: 'receipt',
        file_size_bytes: 1,
        document_amount: amount,
        document_currency: currency,
      }) as GearDocument
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      doc('a', 10, 'EUR'),
      doc('b', 5, 'CHF'),
      doc('c', 2.5, 'EUR'),
      doc('d', 3),
    ])
    renderSection()
    expect(await screen.findByText('Dokumentierte Kosten: 12,50 € · 5,00 CHF · 3,00')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: /Dokument hinzufügen/ }))
    await userEvent.upload(
      document.querySelector('input[type="file"]')!,
      new File(['%PDF'], 'bill.pdf', { type: 'application/pdf' }),
    )
    const upload = screen.getByRole('button', { name: 'Hochladen' })
    expect(upload).toBeEnabled()
    await userEvent.type(screen.getByPlaceholderText('0.00'), '20')
    expect(upload).toBeDisabled()
    await userEvent.type(screen.getByRole('combobox', { name: 'Währung' }), 'sek{Enter}')
    expect(upload).toBeEnabled()
    await userEvent.click(upload)
    expect(vi.mocked(uploadGearDocument).mock.calls[0][2]).toMatchObject({
      document_amount: 20,
      document_currency: 'SEK',
    })
  })

  it('says when a document is too large instead of ignoring it', async () => {
    vi.mocked(uploadGearDocument).mockClear()
    renderSection()
    await userEvent.click(await screen.findByRole('button', { name: /Dokument hinzufügen/ }))
    const pick = (name: string, size: number) => {
      const file = new File(['%PDF'], name, { type: 'application/pdf' })
      Object.defineProperty(file, 'size', { value: size })
      return userEvent.upload(document.querySelector('input[type="file"]')!, file)
    }
    const limit = 30 * 1024 * 1024
    await pick('manual.pdf', limit)
    expect(screen.getByText('manual.pdf')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()

    // The file chosen before is not uploaded in place of the refused one.
    await pick('scan.pdf', limit + 1)
    expect(screen.getByRole('alert')).toHaveTextContent('größer als 30 MB')
    expect(screen.queryByText('manual.pdf')).toBeNull()
    expect(screen.getByRole('button', { name: 'Hochladen' })).toBeDisabled()

    await pick('manual.pdf', limit)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByRole('button', { name: 'Hochladen' })).toBeEnabled()
  })

  it('gives the reason of the server when it refuses a document', async () => {
    const detail = 'document_amount must be a number from 0 to 99999999.99'
    vi.mocked(uploadGearDocument).mockRejectedValueOnce(new ApiError(400, JSON.stringify({ detail }), { detail }))
    renderSection()
    await userEvent.click(await screen.findByRole('button', { name: /Dokument hinzufügen/ }))
    await userEvent.upload(
      document.querySelector('input[type="file"]')!,
      new File(['%PDF'], 'bill.pdf', { type: 'application/pdf' }),
    )
    await userEvent.click(screen.getByRole('button', { name: 'Hochladen' }))
    expect(await screen.findByText(`Hochladen fehlgeschlagen: ${detail}`)).toBeInTheDocument()
  })

  it('leaves amounts to the cost page where there is one', async () => {
    const showCosts = vi.fn()
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      { id: 'a', content_type: 'application/pdf', doc_type: 'receipt', file_size_bytes: 1, document_amount: 10 },
    ] as GearDocument[])
    renderSection(showCosts)
    await userEvent.click(await screen.findByRole('button', { name: 'Beträge unter „Kosten“ buchen' }))
    expect(showCosts).toHaveBeenCalledOnce()
    expect(screen.queryByText(/Dokumentierte Kosten/)).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: '+ Dokument hinzufügen' }))
    expect(screen.getByText('Den Betrag buchst du danach unter „Kosten“.')).toBeInTheDocument()
    expect(screen.queryByPlaceholderText('0.00')).toBeNull()
    expect(screen.queryByRole('combobox', { name: 'Währung' })).toBeNull()
  })

  it('uses catalog-only generic placeholders for document upload fields', async () => {
    const user = userEvent.setup()
    vi.mocked(fetchGearDocuments).mockResolvedValue([])

    const { container } = renderSection()

    const toggle = await screen.findByRole('button', { name: 'Dokumente' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await user.click(await screen.findByRole('button', { name: '+ Dokument hinzufügen' }))

    expect(container.querySelector('input[type="text"]')).toHaveAttribute('placeholder', 'z. B. Kaufbeleg')
    expect(container.querySelector('input[type="number"]')).toHaveAttribute('placeholder', '0.00')

    const source = readFileSync(resolve(process.cwd(), 'src/components/GearDocumentSection.tsx'), 'utf8')
    expect(source).not.toMatch(/gearPages\.documents\.placeholders\.(?:title|amount)['"`],\s*\{\s*defaultValue:/)
  })

  it('TestPdfPreviewHasZoomPrintDownloadTextLayerAndResizeHandle', async () => {
    const user = userEvent.setup()
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      gearDocumentFixture({
        id: 'pdf-1',
        content_type: 'application/pdf',
        original_filename: 'manual.pdf',
      }),
    ])
    vi.mocked(downloadGearDocument).mockResolvedValue(pdfBlob('pdf-1'))

    renderSection()

    await user.click(await screen.findByText('manual.pdf'))

    expect(await screen.findByRole('separator', { name: 'Vorschau-Breite ändern' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '-' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '+' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Drucken' })).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Herunterladen' }).length).toBeGreaterThan(0)

    await waitFor(() => {
      expect(screen.getByTestId('pdf-page')).toHaveAttribute('data-text-layer', 'true')
      expect(screen.getByTestId('pdf-page')).toHaveAttribute('data-annotation-layer', 'true')
    })
  })

  it('loads the document viewer worker and data files from the own origin', async () => {
    const user = userEvent.setup()
    pdfMock.documentProps.length = 0
    pdfMock.broken = false
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      gearDocumentFixture({ id: 'pdf-2', content_type: 'application/pdf', original_filename: 'sheet.pdf' }),
    ])
    const blob = pdfBlob('pdf-2')
    vi.mocked(downloadGearDocument).mockResolvedValue(blob)

    renderSection()
    await user.click(await screen.findByText('sheet.pdf'))
    await screen.findByTestId('pdf-document')

    const origin = window.location.origin
    const workerSrc = new URL(pdfMock.pdfjs.GlobalWorkerOptions.workerSrc, window.location.href)
    expect(workerSrc.origin).toBe(origin)
    expect(workerSrc.pathname).toBe('/assets/pdfjs/0.0.1-test/pdf.worker.min.js')

    const { file, options } = pdfMock.documentProps.at(-1) ?? {}
    // The viewer gets the downloaded bytes, not an object URL it would fetch.
    expect(file).toBe(blob)
    const opts = options as Record<string, unknown>
    for (const key of ['cMapUrl', 'standardFontDataUrl', 'wasmUrl']) {
      const url = new URL(String(opts[key]), window.location.href)
      expect(url.origin).toBe(origin)
      expect(url.pathname.startsWith('/assets/pdfjs/0.0.1-test/')).toBe(true)
    }
    expect(opts.useWasm).toBe(false)
    // Re-renders must not hand react-pdf a new options object (it reloads the document).
    expect(new Set(pdfMock.documentProps.map(p => p.options)).size).toBe(1)
  })

  it('reports a broken PDF in the preview and keeps the page', async () => {
    const user = userEvent.setup()
    pdfMock.broken = true
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      gearDocumentFixture({ id: 'pdf-1', content_type: 'application/pdf', original_filename: 'broken.pdf' }),
    ])

    renderSection()
    await user.click(await screen.findByText('broken.pdf'))

    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('gearPages.documents.previewLoadFailed'))
    expect(screen.getAllByText('broken.pdf').length).toBeGreaterThan(1)
  })

  it('shows its own loading and error state for a page', async () => {
    const user = userEvent.setup()
    pdfMock.broken = false
    pdfMock.pageState = 'loading'
    openPdfFixture('pdf-1', 'pages.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('pages.pdf'))
    const viewer = await screen.findByTestId('pdf-document')
    expect(viewer).not.toHaveTextContent('Loading page…')
    expect(within(viewer).getByRole('img', { name: i18n.t('common.loading') })).toBeInTheDocument()
    unmount()

    pdfMock.pageState = 'broken'
    renderSection()
    await user.click(await screen.findByText('pages.pdf'))
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('gearPages.documents.previewLoadFailed'))
    pdfMock.pageState = 'ready'
  })

  it('is a dialog that keeps the focus and returns it', async () => {
    const user = userEvent.setup()
    pdfMock.broken = false
    openPdfFixture('pdf-1', 'focus.pdf')

    renderSection()
    const opener = (await screen.findByText('focus.pdf')).closest('button')
    if (!opener) throw new Error('the document is no button')
    await user.click(opener)

    const dialog = screen.getByRole('dialog', { name: 'focus.pdf' })
    await within(dialog).findByTestId('pdf-page')
    const first = within(dialog).getByRole('button', { name: i18n.t('common.close') })
    expect(first).toHaveFocus()
    await user.tab({ shift: true })
    expect(dialog).toContainElement(document.activeElement as HTMLElement)
    expect(first).not.toHaveFocus()
    await user.tab()
    expect(first).toHaveFocus()

    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(opener).toHaveFocus()
  })

  it('prints the rendered pages of the loaded document from the page itself', async () => {
    const user = userEvent.setup()
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const printed: Array<{ images: number; printing: boolean }> = []
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => {
      const container = document.body.querySelector('[data-print-document]')
      printed.push({
        images: container?.querySelectorAll('img').length ?? 0,
        printing: document.documentElement.classList.contains('printing-document'),
      })
      window.dispatchEvent(new Event('beforeprint'))
    })
    pdfMock.renders.length = 0
    openPdfFixture('pdf-3', 'invoice.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('invoice.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.click(printButton)

    await waitFor(() => expect(printSpy).toHaveBeenCalledTimes(1))
    // Both pages, rendered for printing at 150 dpi (A4: 595 x 842 pt).
    expect(pdfMock.renders.map(r => r.page)).toEqual([1, 2])
    expect(pdfMock.renders[0]).toMatchObject({ width: 1239, height: 1754, intent: 'print', annotationMode: 3 })
    expect(printed).toEqual([{ images: 2, printing: true }])
    expect(openSpy).not.toHaveBeenCalled()
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Drucken' })).toHaveAttribute('aria-disabled', 'false'),
    )
    expect(screen.queryByText('Jetzt drucken')).toBeNull()

    // afterprint alone does not release the pages: some browsers fire it
    // before their print sheet has rendered the page.
    window.dispatchEvent(new Event('afterprint'))
    expect(document.body.querySelectorAll('[data-print-document]')).toHaveLength(1)
    expect(document.documentElement.classList.contains('printing-document')).toBe(true)

    // The next print uses the same pages without rendering them again;
    // closing the preview releases them.
    await user.click(screen.getByRole('button', { name: 'Drucken' }))
    await waitFor(() => expect(printSpy).toHaveBeenCalledTimes(2))
    expect(pdfMock.renders.map(r => r.page)).toEqual([1, 2])
    expect(printed[1]).toEqual({ images: 2, printing: true })
    expect(document.body.querySelectorAll('[data-print-document]')).toHaveLength(1)
    unmount()
    expect(document.body.querySelector('[data-print-document]')).toBeNull()
    expect(document.documentElement.classList.contains('printing-document')).toBe(false)
    expect(URL.revokeObjectURL).toHaveBeenCalled()

    openSpy.mockRestore()
    printSpy.mockRestore()
  })

  it('shows the preparation progress and reports a failed print without its details', async () => {
    const user = userEvent.setup()
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => {})
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    let openGate: () => void = () => {}
    pdfMock.setRenderGate(new Promise(resolve => (openGate = resolve)))
    toastMock.addToast.mockClear()
    pdfMock.setFailPage(2)
    openPdfFixture('pdf-4', 'broken.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('broken.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.click(printButton)

    expect(await screen.findByRole('status')).toHaveTextContent('Druck wird vorbereitet (0/2)')
    // Still focusable while busy, but marked as unavailable.
    expect(printButton).toHaveAttribute('aria-disabled', 'true')
    expect(printButton).toHaveAttribute('aria-busy', 'true')
    expect(printButton).not.toBeDisabled()
    openGate()

    await waitFor(() =>
      expect(toastMock.addToast).toHaveBeenCalledWith({
        type: 'error',
        title: 'Drucken fehlgeschlagen',
        message: 'Lade das Dokument herunter und drucke es mit einem Programm auf deinem Gerät.',
        duration: 0,
      }),
    )
    expect(consoleError).toHaveBeenCalledWith('Printing the document failed', expect.any(Error))
    expect(printSpy).not.toHaveBeenCalled()
    expect(document.body.querySelector('[data-print-document]')).toBeNull()
    expect(document.documentElement.classList.contains('printing-document')).toBe(false)
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    expect(screen.getByRole('status')).toHaveTextContent('')

    unmount()
    pdfMock.setFailPage(null)
    pdfMock.setRenderGate(null)
    printSpy.mockRestore()
    consoleError.mockRestore()
  })

  it('cancels the preparation, and prepares only once on a double click', async () => {
    const user = userEvent.setup()
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    let openGate: () => void = () => {}
    pdfMock.setRenderGate(new Promise(resolve => (openGate = resolve)))
    pdfMock.renders.length = 0
    pdfMock.cancels.length = 0
    toastMock.addToast.mockClear()
    openPdfFixture('pdf-5', 'long.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('long.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.dblClick(printButton)
    await waitFor(() => expect(pdfMock.renders).toHaveLength(1))

    await user.click(screen.getByRole('button', { name: 'Druckvorbereitung abbrechen' }))
    expect(screen.queryByRole('button', { name: 'Druckvorbereitung abbrechen' })).toBeNull()
    // Screen readers hear the cancel.
    expect(screen.getByRole('status')).toHaveTextContent('Druckvorbereitung abgebrochen')
    // The page being rendered is cancelled; until it has stopped, the print
    // button stays busy and a click starts nothing.
    expect(pdfMock.cancels).toEqual([1])
    expect(printButton).toHaveAttribute('aria-disabled', 'true')
    expect(printButton).toHaveAttribute('aria-busy', 'true')
    await user.click(printButton)
    expect(pdfMock.renders).toHaveLength(1)

    openGate()
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    expect(pdfMock.renders).toHaveLength(1)
    expect(printSpy).not.toHaveBeenCalled()
    expect(toastMock.addToast).not.toHaveBeenCalled()
    expect(document.body.querySelector('[data-print-document]')).toBeNull()
    expect(screen.getByRole('status')).toHaveTextContent('Druckvorbereitung abgebrochen')

    // A new print prepares the document from the start.
    await user.click(printButton)
    await waitFor(() => expect(printSpy).toHaveBeenCalledTimes(1))
    expect(pdfMock.renders.map(r => r.page)).toEqual([1, 1, 2])

    unmount()
    pdfMock.setRenderGate(null)
    printSpy.mockRestore()
  })

  it('announces the preparation in coarse steps and shows every page', async () => {
    const user = userEvent.setup()
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    const gates = new Map<number, () => void>()
    pdfMock.setRenderGate(page => new Promise<void>(resolve => gates.set(page, resolve)))
    pdfMock.document.numPages = 20
    openPdfFixture('pdf-9', 'steps.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('steps.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.click(printButton)

    const status = await screen.findByRole('status')
    const openPage = async (page: number) => {
      await waitFor(() => expect(gates.has(page)).toBe(true))
      gates.get(page)?.()
    }
    expect(status).toHaveTextContent('Druck wird vorbereitet (0/20)')
    await openPage(1)
    // Every page shows, outside the status region; one page out of 20 is
    // not yet a tenth.
    const shown = await screen.findByText('Druck wird vorbereitet (1/20)')
    expect(shown.closest('[role="status"], [aria-live]')).toBeNull()
    expect(status).toHaveTextContent('Druck wird vorbereitet (0/20)')
    await openPage(2)
    await waitFor(() => expect(status).toHaveTextContent('Druck wird vorbereitet (2/20)'))
    await openPage(3)
    await screen.findByText('Druck wird vorbereitet (3/20)')
    expect(status).toHaveTextContent('Druck wird vorbereitet (2/20)')
    for (let page = 4; page <= 20; page++) await openPage(page)

    await waitFor(() => expect(printSpy).toHaveBeenCalledTimes(1))
    expect(status).toHaveTextContent('Druck vorbereitet')

    unmount()
    pdfMock.document.numPages = 2
    pdfMock.setRenderGate(null)
    printSpy.mockRestore()
  })

  it('stops the preparation when the preview closes', async () => {
    const user = userEvent.setup()
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => {})
    let openGate: () => void = () => {}
    pdfMock.setRenderGate(new Promise(resolve => (openGate = resolve)))
    toastMock.addToast.mockClear()
    openPdfFixture('pdf-6', 'closing.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('closing.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.click(printButton)
    await screen.findByRole('button', { name: 'Druckvorbereitung abbrechen' })

    pdfMock.cancels.length = 0
    unmount()
    expect(pdfMock.cancels).toEqual([1])
    openGate()
    await new Promise(resolve => setTimeout(resolve, 20))

    expect(printSpy).not.toHaveBeenCalled()
    expect(toastMock.addToast).not.toHaveBeenCalled()
    expect(document.body.querySelector('[data-print-document]')).toBeNull()
    expect(document.documentElement.classList.contains('printing-document')).toBe(false)

    pdfMock.setRenderGate(null)
    printSpy.mockRestore()
  })

  it('offers to print from a new click when the browser did not open the dialog', async () => {
    const user = userEvent.setup()
    // No beforeprint: the browser ignored print().
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => {})
    openPdfFixture('pdf-7', 'ignored.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('ignored.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))
    await user.click(printButton)

    const printNow = await screen.findByRole('button', { name: 'Jetzt drucken' }, { timeout: 3000 })
    expect(screen.getByText('Der Browser hat den Druckdialog nicht geöffnet.')).toBeInTheDocument()
    expect(document.body.querySelector('[data-print-document]')).not.toBeNull()

    printSpy.mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    await user.click(printNow)
    expect(printSpy).toHaveBeenCalledTimes(2)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Jetzt drucken' })).toBeNull())
    expect(pdfMock.renders.filter(r => r.page === 1).length).toBeGreaterThan(0)

    // The print button, too, opens the dialog from its own click with the
    // pages already prepared, instead of rendering them again.
    printSpy.mockImplementation(() => {})
    const rendered = pdfMock.renders.length
    await user.click(printButton)
    await screen.findByRole('button', { name: 'Jetzt drucken' }, { timeout: 3000 })
    printSpy.mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    await user.click(printButton)
    expect(printSpy).toHaveBeenCalledTimes(4)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Jetzt drucken' })).toBeNull())
    expect(pdfMock.renders).toHaveLength(rendered)

    unmount()
    printSpy.mockRestore()
  })

  it('asks before printing a long document and prints it at a lower resolution', async () => {
    const user = userEvent.setup()
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    pdfMock.document.numPages = 51
    pdfMock.renders.length = 0
    openPdfFixture('pdf-8', 'catalogue.pdf')

    const { unmount } = renderSection()
    await user.click(await screen.findByText('catalogue.pdf'))
    const printButton = await screen.findByRole('button', { name: 'Drucken' })
    await waitFor(() => expect(printButton).toHaveAttribute('aria-disabled', 'false'))

    await user.click(printButton)
    expect(await screen.findByText('Langes Dokument drucken?')).toBeInTheDocument()
    expect(screen.getByText(/Dieses Dokument hat 51 Seiten/)).toBeInTheDocument()
    expect(screen.getByText(/Datei herunterzuladen/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(screen.queryByText('Langes Dokument drucken?')).toBeNull()
    // Closing the dialog keeps the preview open.
    expect(screen.getByRole('button', { name: 'Drucken' })).toBeInTheDocument()
    expect(pdfMock.renders).toHaveLength(0)

    await user.click(printButton)
    await user.click(await screen.findByRole('button', { name: 'Trotzdem drucken' }))
    await waitFor(() => expect(printSpy).toHaveBeenCalledTimes(1))
    expect(pdfMock.renders).toHaveLength(51)
    // 100 dpi instead of 150 (A4: 595 x 842 pt).
    expect(pdfMock.renders[0]).toMatchObject({ width: 826, height: 1169 })

    unmount()
    pdfMock.document.numPages = 2
    printSpy.mockRestore()
  })

  it('tells before deleting a receipt that workshop bookings keep their amounts', async () => {
    const user = userEvent.setup()
    openPdfFixture('pdf-receipt', 'receipt.pdf')
    renderSection()
    await user.click(await screen.findByText('receipt.pdf'))
    await user.click(await screen.findByRole('button', { name: 'Löschen' }))
    expect(await screen.findByText('Dokument löschen?')).toBeInTheDocument()
    expect(
      screen.getByText(
        'Werkstatt-Buchungen mit diesem Beleg behalten ihren Betrag und zeigen „Beleg gelöscht“. Teile und Ausrüstung bleiben erhalten.',
      ),
    ).toBeInTheDocument()
  })

  it('uses generic labels for unknown document type and processing status values', async () => {
    vi.mocked(fetchGearDocuments).mockResolvedValue([
      gearDocumentFixture({
        doc_type: 'backend_private_doc_type' as unknown as GearDocument['doc_type'],
        processing_status: 'backend_private_status' as unknown as GearDocument['processing_status'],
      }),
    ])

    renderSection()

    expect(await screen.findByText('doc.pdf')).toBeInTheDocument()
    expect(screen.getByText('Unbekannter Dokumenttyp')).toBeInTheDocument()
    expect(screen.getByText('Unbekannter Status')).toBeInTheDocument()
    expect(screen.queryByText('backend_private_doc_type')).not.toBeInTheDocument()
    expect(screen.queryByText('backend_private_status')).not.toBeInTheDocument()
  })
})

function openPdfFixture(id: string, filename: string) {
  vi.mocked(fetchGearDocuments).mockResolvedValue([
    gearDocumentFixture({ id, content_type: 'application/pdf', original_filename: filename }),
  ])
  vi.mocked(downloadGearDocument).mockResolvedValue(pdfBlob(id))
}

function gearDocumentFixture(overrides: Partial<GearDocument> = {}): GearDocument {
  return {
    id: 'doc-1',
    gear_id: 'gear-1',
    component_id: null,
    service_event_id: null,
    doc_type: 'manual',
    title: null,
    original_filename: 'doc.pdf',
    content_type: 'application/pdf',
    file_size_bytes: 1024,
    file_hash: 'hash',
    processing_status: 'processed',
    created_at: '2026-05-11T00:00:00Z',
    ...overrides,
  }
}
