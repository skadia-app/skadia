import { useCallback, useEffect, useEffectEvent, useId, useMemo, useRef, useState } from 'react'
import 'react-pdf/dist/Page/TextLayer.css'
import 'react-pdf/dist/Page/AnnotationLayer.css'
import { Printer } from 'lucide-react'
import type { PDFDocumentProxy } from 'pdfjs-dist'
import { useTranslation } from 'react-i18next'
import ConfirmModal from '@/components/ConfirmModal'
import { Spinner } from '@/components/ui/Spinner'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import { pdfjsDocumentOptions, pdfjsWorkerSrc } from '@/lib/pdfjsAssets'
import { LARGE_PRINT_PAGES, preparePrint, type PreparedPrint } from '@/lib/printPdfDocument'
import { useToast } from '@/lib/toast'
import { triggerUrlDownload } from '@/lib/utils'

interface DocumentPreviewPanelProps {
  /** Identifies the document; a change loads the new one. */
  documentId: string
  contentType: string
  filename: string
  title?: string | null
  /** Line below the title, such as type and size. */
  details?: string
  load: () => Promise<Blob>
  onClose: () => void
  /** Without it the panel offers no deletion. */
  onDelete?: () => void
}

/** Side sheet that shows a stored PDF or image with zoom, print and download. */
export default function DocumentPreviewPanel({
  documentId,
  contentType,
  filename,
  title,
  details,
  load,
  onClose,
  onDelete,
}: DocumentPreviewPanelProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // The downloaded document: the Blob feeds the PDF viewer directly (no fetch
  // of an object URL), the object URL serves images and the download button.
  const [content, setContent] = useState<{ blob: Blob; url: string } | null>(null)
  // The document could not be downloaded, read or decoded: the preview says
  // so instead of spinning forever or showing a broken image.
  const [previewFailed, setPreviewFailed] = useState(false)
  // The page whose canvas could not be rendered; navigating to another page
  // leaves the failure behind.
  const [failedPage, setFailedPage] = useState<number | null>(null)
  const blobUrl = content?.url ?? null
  const [numPages, setNumPages] = useState<number | null>(null)
  // The loaded document, used to render the pages for printing.
  const [pdfDocument, setPdfDocument] = useState<PDFDocumentProxy | null>(null)
  // A print is in preparation from the click until the rendering has really
  // stopped, also after a cancel; the print button stays busy meanwhile.
  const [printPreparing, setPrintPreparing] = useState(false)
  // Visible progress, per page; the status region below announces only the
  // start, every tenth of the pages and the end.
  const [printProgress, setPrintProgress] = useState<{ done: number; total: number } | null>(null)
  const [printAnnouncement, setPrintAnnouncement] = useState('')
  // Long documents ask before printing; a print the browser did not start
  // offers to print again from a click.
  const [confirmLargePrint, setConfirmLargePrint] = useState(false)
  const [printNotStarted, setPrintNotStarted] = useState(false)
  const [currentPage, setCurrentPage] = useState(1)
  const [pdfModule, setPdfModule] = useState<typeof import('react-pdf') | null>(null)
  const [viewerFailed, setViewerFailed] = useState(false)
  const [zoom, setZoom] = useState(1)
  const [panelWidth, setPanelWidth] = useState(() => {
    if (typeof window === 'undefined') return 720
    return Math.min(Math.max(Math.round(window.innerWidth * 0.42), 560), 980)
  })

  const loadBlob = useEffectEvent(() => load())
  useEffect(() => {
    let url: string | null = null
    let cancelled = false
    setPreviewFailed(false)
    setFailedPage(null)
    loadBlob()
      .then(blob => {
        if (cancelled) return
        url = URL.createObjectURL(blob)
        setContent({ blob, url })
      })
      .catch(() => {
        if (!cancelled) setPreviewFailed(true)
      })
    return () => {
      cancelled = true
      if (url) URL.revokeObjectURL(url)
    }
  }, [documentId])

  // react-pdf and pdf.js (with the polyfills of its legacy build) load only
  // here, for PDFs; every build checks that no page loads them earlier
  // (vite-plugins/pdfjsAssets.ts). Worker and data files come from the own
  // origin (see lib/pdfjsAssets.ts); the policy blocks every other one.
  useEffect(() => {
    if (contentType !== 'application/pdf') return
    let cancelled = false
    setViewerFailed(false)
    import('react-pdf')
      .then(mod => {
        if (cancelled) return
        mod.pdfjs.GlobalWorkerOptions.workerSrc = pdfjsWorkerSrc(mod.pdfjs.version)
        setPdfModule(mod)
      })
      .catch(() => {
        if (!cancelled) setViewerFailed(true)
      })
    return () => {
      cancelled = true
    }
  }, [documentId, contentType])

  // Stable per module: a new options object makes react-pdf reload the document.
  const pdfOptions = useMemo(() => (pdfModule ? pdfjsDocumentOptions(pdfModule.pdfjs.version) : undefined), [pdfModule])

  const handleDownload = useCallback(async () => {
    if (!blobUrl) return
    triggerUrlDownload(blobUrl, filename)
  }, [blobUrl, filename])

  // A print in preparation (aborted when the preview closes, the document
  // changes or the user cancels; the ref is cleared once the preparation has
  // ended) and the prepared pages of pdfDocument (printed again by the print
  // button; released when the preview closes, the document changes, or once
  // the browser has finished printing; see lib/printPdfDocument.ts).
  const printAbortRef = useRef<AbortController | null>(null)
  const preparedPrintRef = useRef<PreparedPrint | null>(null)
  useEffect(() => {
    if (!pdfDocument) return
    return () => {
      printAbortRef.current?.abort()
      preparedPrintRef.current?.dispose()
      preparedPrintRef.current = null
    }
  }, [pdfDocument])

  const reportPrintFailure = useCallback(
    (err: unknown) => {
      console.error('Printing the document failed', err)
      addToast({
        type: 'error',
        title: t('gearPages.documents.printFailed'),
        message: t('gearPages.documents.printFailedHint'),
        duration: 0,
      })
    },
    [addToast, t],
  )

  // Opens the print dialog. Browsers may ignore the request when the click
  // that started the preparation lies too far back; the notice then offers
  // to print from a new click.
  const openPrintDialog = useCallback(
    async (prepared: PreparedPrint) => {
      setPrintNotStarted(false)
      try {
        const started = await prepared.print()
        if (preparedPrintRef.current === prepared) setPrintNotStarted(!started)
      } catch (err) {
        if (preparedPrintRef.current === prepared) preparedPrintRef.current = null
        reportPrintFailure(err)
      }
    },
    [reportPrintFailure],
  )

  const startPrint = useCallback(async () => {
    if (!pdfDocument || !pdfModule || printAbortRef.current) return
    preparedPrintRef.current?.dispose()
    preparedPrintRef.current = null
    setPrintNotStarted(false)
    const controller = new AbortController()
    printAbortRef.current = controller
    const pageCount = pdfDocument.numPages
    setPrintPreparing(true)
    setPrintProgress({ done: 0, total: pageCount })
    setPrintAnnouncement(t('gearPages.documents.printPreparing', { done: 0, total: pageCount }))
    let announcedStep = 0
    // After an abort, a cancel by the user stays announced; other aborts
    // (preview closed, document changed) clear the status.
    const cancelledText = t('gearPages.documents.printCancelled')
    const keepCancelAnnouncement = () => setPrintAnnouncement(text => (text === cancelledText ? text : ''))
    let prepared: PreparedPrint | null = null
    try {
      prepared = await preparePrint(pdfDocument, {
        annotationMode: pdfModule.pdfjs.AnnotationMode.ENABLE_STORAGE,
        signal: controller.signal,
        onProgress: (done, total) => {
          if (controller.signal.aborted) return
          setPrintProgress({ done, total })
          const step = Math.floor((done * 10) / total)
          if (step > announcedStep && done < total) {
            announcedStep = step
            setPrintAnnouncement(t('gearPages.documents.printPreparing', { done, total }))
          }
        },
        onRelease: () => {
          if (prepared !== null && preparedPrintRef.current === prepared) {
            preparedPrintRef.current = null
            setPrintNotStarted(false)
          }
        },
      })
    } catch (err) {
      if (controller.signal.aborted) {
        keepCancelAnnouncement()
      } else {
        reportPrintFailure(err)
        setPrintAnnouncement('')
      }
      return
    } finally {
      if (printAbortRef.current === controller) {
        printAbortRef.current = null
        setPrintPreparing(false)
        setPrintProgress(null)
      }
    }
    if (controller.signal.aborted) {
      prepared.dispose()
      keepCancelAnnouncement()
      return
    }
    setPrintAnnouncement(t('gearPages.documents.printPrepared'))
    preparedPrintRef.current = prepared
    await openPrintDialog(prepared)
  }, [pdfDocument, pdfModule, openPrintDialog, reportPrintFailure, t])

  const handlePrint = useCallback(() => {
    if (!pdfDocument || printAbortRef.current) return
    // Pages prepared for this document are printed again without rendering
    // them anew, so the click itself opens the dialog.
    const prepared = preparedPrintRef.current
    if (prepared) {
      void openPrintDialog(prepared)
      return
    }
    if (pdfDocument.numPages > LARGE_PRINT_PAGES) {
      setConfirmLargePrint(true)
      return
    }
    void startPrint()
  }, [pdfDocument, openPrintDialog, startPrint])

  // Stops the preparation; the print button stays busy until the page being
  // rendered has stopped (startPrint clears it).
  const cancelPrint = useCallback(() => {
    if (!printAbortRef.current || printAbortRef.current.signal.aborted) return
    printAbortRef.current.abort()
    setPrintProgress(null)
    setPrintAnnouncement(t('gearPages.documents.printCancelled'))
  }, [t])

  const handlePrintNow = useCallback(() => {
    const prepared = preparedPrintRef.current
    if (prepared) void openPrintDialog(prepared)
    else setPrintNotStarted(false)
  }, [openPrintDialog])

  const startResize = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    e.preventDefault()
    const onMove = (moveEvent: MouseEvent) => {
      const nextWidth = window.innerWidth - moveEvent.clientX
      setPanelWidth(Math.min(Math.max(nextWidth, 480), Math.min(window.innerWidth - 80, 1280)))
    }
    const onUp = () => {
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
  }, [])

  const titleId = useId()
  const { panelRef, handleKeyDown, handleFocus } = useDialogFocus(onClose)

  const isPdf = contentType === 'application/pdf'
  const isImage = contentType.startsWith('image/')
  // The sheet is never wider than the window, so a page fits on a phone.
  const pdfWidth = Math.round((Math.min(panelWidth, window.innerWidth) - 48) * zoom)
  const failureText = onDelete ? 'gearPages.documents.previewLoadFailed' : 'gearPages.documents.loadFailed'
  const previewFailureNotice = (
    <div role="alert" className="flex items-center justify-center h-64 text-center text-sm text-neutral-500">
      {t(viewerFailed && !previewFailed ? 'gearPages.documents.viewerFailed' : failureText)}
    </div>
  )
  const previewSpinner = (
    <div role="img" aria-label={t('common.loading')} className="flex items-center justify-center h-64">
      <Spinner className="h-6 w-6 text-neutral-300" />
    </div>
  )

  return (
    <div className="fixed inset-0 z-50 flex" onClick={onClose}>
      {/* Backdrop */}
      <div className="flex-1" />

      {/* Panel */}
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onKeyDown={handleKeyDown}
        onFocus={handleFocus}
        className="relative w-full max-w-none bg-white dark:bg-neutral-900 shadow-2xl border-l border-neutral-200 dark:border-neutral-800 flex flex-col animate-slide-in-right outline-none"
        style={{ width: `min(100vw, ${panelWidth}px)` }}
        onClick={e => e.stopPropagation()}
      >
        <div
          role="separator"
          aria-label={t('gearPages.documents.resizePreview')}
          aria-orientation="vertical"
          onMouseDown={startResize}
          className="absolute left-0 top-0 h-full w-1.5 -translate-x-1/2 cursor-col-resize hover:bg-accent-DEFAULT/40"
        />
        {/* Header */}
        <div className="flex items-center justify-between px-5 py-4 border-b border-neutral-100 dark:border-neutral-800">
          <div className="min-w-0">
            <h3 id={titleId} className="text-sm font-semibold text-neutral-900 dark:text-neutral-100 truncate">
              {title || filename}
            </h3>
            <p className="text-xs text-neutral-500 mt-0.5">{details}</p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label={t('common.close')}
            className="w-8 h-8 rounded-full hover:bg-neutral-100 dark:hover:bg-neutral-800 flex items-center justify-center text-neutral-400 hover:text-neutral-600 cursor-pointer transition-colors flex-shrink-0"
          >
            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
              <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
            </svg>
          </button>
        </div>

        {isPdf && (
          <div className="flex items-center justify-between gap-3 px-5 py-2 border-b border-neutral-100 dark:border-neutral-800">
            <div className="flex items-center gap-2 text-xs text-neutral-600 dark:text-neutral-400">
              <button
                type="button"
                onClick={() => setZoom(z => Math.max(0.5, Math.round((z - 0.1) * 10) / 10))}
                className="px-2 py-1 rounded-md border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-40"
                disabled={zoom <= 0.5}
              >
                -
              </button>
              <span className="w-12 text-center tabular-nums">{Math.round(zoom * 100)}%</span>
              <button
                type="button"
                onClick={() => setZoom(z => Math.min(2.5, Math.round((z + 0.1) * 10) / 10))}
                className="px-2 py-1 rounded-md border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-40"
                disabled={zoom >= 2.5}
              >
                +
              </button>
            </div>
            <div className="flex items-center gap-2">
              <span className="text-xs text-neutral-500 dark:text-neutral-400 tabular-nums whitespace-nowrap">
                {printProgress ? t('gearPages.documents.printPreparing', printProgress) : ''}
              </span>
              <span role="status" className="sr-only">
                {printAnnouncement}
              </span>
              {printProgress && (
                <button
                  type="button"
                  onClick={cancelPrint}
                  aria-label={t('gearPages.documents.printCancel')}
                  className="px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800"
                >
                  {t('common.cancel')}
                </button>
              )}
              <button
                type="button"
                onClick={handlePrint}
                aria-disabled={!pdfDocument || printPreparing}
                aria-busy={printPreparing}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 aria-disabled:opacity-40 aria-disabled:cursor-not-allowed"
              >
                {printPreparing && <Spinner className="h-3 w-3" />}
                {t('gearPages.documents.print')}
              </button>
              <button
                type="button"
                onClick={handleDownload}
                disabled={!blobUrl}
                className="px-2.5 py-1 rounded-md text-xs font-medium text-white bg-[var(--color-accent-DEFAULT,#F97316)] hover:bg-[var(--color-accent-600,#EA580C)] disabled:opacity-40"
              >
                {t('gearPages.documents.download')}
              </button>
            </div>
          </div>
        )}

        {printNotStarted && (
          <div className="mx-5 mt-3 flex items-center gap-3 rounded-lg border px-3 py-2 text-sm bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300">
            <Printer className="h-4 w-4 shrink-0" aria-hidden="true" />
            <p className="flex-1">{t('gearPages.documents.printNotStarted')}</p>
            <button
              type="button"
              onClick={handlePrintNow}
              className="px-3 py-1.5 rounded-lg text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors cursor-pointer"
            >
              {t('gearPages.documents.printNow')}
            </button>
          </div>
        )}

        {/* Content */}
        <div className="flex-1 overflow-auto p-5">
          {previewFailed || viewerFailed ? (
            previewFailureNotice
          ) : !blobUrl || (isPdf && !pdfModule) ? (
            previewSpinner
          ) : isPdf && pdfModule ? (
            <div className="flex flex-col items-center gap-3">
              <pdfModule.Document
                file={content?.blob}
                options={pdfOptions}
                // Without Suspense a slow or failing load stays inside the preview:
                // the viewer would otherwise hand it to the page-level boundaries,
                // which hide the whole page, and every reveal reruns the download
                // above, giving the viewer a new Blob and starting the load again.
                suspense={false}
                error={previewFailureNotice}
                onSourceError={() => setPreviewFailed(true)}
                onLoadSuccess={pdf => {
                  setNumPages(pdf.numPages)
                  setPdfDocument(pdf)
                }}
                loading={previewSpinner}
              >
                {failedPage === currentPage ? (
                  previewFailureNotice
                ) : (
                  <pdfModule.Page
                    pageNumber={currentPage}
                    width={pdfWidth}
                    renderAnnotationLayer
                    renderTextLayer
                    suspense={false}
                    loading={previewSpinner}
                    error={previewFailureNotice}
                    onRenderError={() => setFailedPage(currentPage)}
                  />
                )}
              </pdfModule.Document>
              {numPages && numPages > 1 && (
                <div className="flex items-center gap-3 text-sm text-neutral-600 dark:text-neutral-400">
                  <button
                    onClick={() => setCurrentPage(p => Math.max(1, p - 1))}
                    disabled={currentPage <= 1}
                    className="w-7 h-7 rounded-full hover:bg-neutral-100 dark:hover:bg-neutral-800 flex items-center justify-center disabled:opacity-30 cursor-pointer disabled:cursor-not-allowed"
                  >
                    &#8249;
                  </button>
                  <span>
                    {currentPage} / {numPages}
                  </span>
                  <button
                    onClick={() => setCurrentPage(p => Math.min(numPages, p + 1))}
                    disabled={currentPage >= numPages}
                    className="w-7 h-7 rounded-full hover:bg-neutral-100 dark:hover:bg-neutral-800 flex items-center justify-center disabled:opacity-30 cursor-pointer disabled:cursor-not-allowed"
                  >
                    &#8250;
                  </button>
                </div>
              )}
            </div>
          ) : isImage ? (
            <img
              src={blobUrl}
              alt={title ?? filename}
              className="max-w-full rounded-lg"
              onError={() => setPreviewFailed(true)}
            />
          ) : (
            <div className="flex flex-col items-center justify-center h-64 text-neutral-400 text-sm gap-2">
              <svg className="w-12 h-12" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M4 4a2 2 0 012-2h4.586A2 2 0 0112 2.586L15.414 6A2 2 0 0116 7.414V16a2 2 0 01-2 2H6a2 2 0 01-2-2V4z"
                  clipRule="evenodd"
                />
              </svg>
              <p>{t('gearPages.documents.previewUnavailable')}</p>
              <p className="text-xs">{contentType}</p>
            </div>
          )}
        </div>

        {confirmLargePrint && pdfDocument && (
          <ConfirmModal
            title={t('gearPages.documents.printLargeTitle')}
            message={[
              t('gearPages.documents.printLargeMessage', { count: pdfDocument.numPages }),
              t('gearPages.documents.printLargeHint'),
            ]}
            confirmLabel={t('gearPages.documents.printLargeConfirm')}
            confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
            onConfirm={() => {
              setConfirmLargePrint(false)
              void startPrint()
            }}
            onClose={() => setConfirmLargePrint(false)}
          />
        )}

        {/* Footer */}
        <div className="flex items-center justify-between px-5 py-3 border-t border-neutral-100 dark:border-neutral-800">
          {onDelete && (
            <button onClick={onDelete} className="text-xs text-rose-500 hover:text-rose-600 cursor-pointer font-medium">
              {t('gearPages.actions.delete')}
            </button>
          )}
          <button
            onClick={handleDownload}
            disabled={!blobUrl}
            className="ml-auto px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-[var(--color-accent-DEFAULT,#F97316)] hover:bg-[var(--color-accent-600,#EA580C)] disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {t('gearPages.documents.download')}
          </button>
        </div>
      </div>
    </div>
  )
}
