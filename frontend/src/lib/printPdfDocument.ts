import type { PDFDocumentProxy } from 'pdfjs-dist'

// Prints a PDF that the preview has already loaded with pdf.js. The pages are
// rendered to images inside a container on the page itself, and print styles
// (index.css, `[data-print-document]`) hide everything else while the browser
// prints. This works without a built-in PDF viewer (which a frame or new tab
// would need) and without loosening the page's content policy: the images
// are blob: URLs, which img-src allows.
//
// When the pages are released: some browsers fire `afterprint` right after
// print() returns, before their print sheet has rendered the page, so
// `afterprint` alone never releases them. They stay until the caller
// disposes them (next print, preview closed), or until the browser has shown
// that it is done: it switched to print media (a `change` of
// matchMedia('print')), fired `afterprint` and is back on screen media; the
// pages are then released after PRINT_RELEASE_DELAY_MS. A browser that never
// reports the media switch keeps them until the caller disposes them.

/** Print resolution in dots per inch; PDF user space has 72 units per inch. */
export const PRINT_DPI = 150

/** Print resolution for documents with more than LARGE_PRINT_PAGES pages. */
export const LARGE_PRINT_DPI = 100

/**
 * Page count above which the preview asks before printing and renders at
 * LARGE_PRINT_DPI. An A4 page at 150 dpi is 1240 × 1754 pixels, about 8.7 MB
 * once decoded, so 50 pages are about 435 MB: still manageable on phones and
 * small laptops. Longer documents are better downloaded and printed with a
 * program on the device; at 100 dpi a page needs less than half the memory.
 */
export const LARGE_PRINT_PAGES = 50

/** Upper bound for one page canvas, below the limits of mobile browsers. */
export const MAX_PRINT_CANVAS_PIXELS = 4096 * 4096

/**
 * A page whose PNG needs more than this many bytes per pixel is mostly
 * photographic (scans, photos); it is stored as JPEG when that is smaller.
 * Pages of text and vector graphics compress far below it and stay PNG, so
 * their text keeps sharp edges.
 */
export const PHOTO_PNG_BYTES_PER_PIXEL = 1

/** JPEG quality for photographic pages. */
export const PRINT_JPEG_QUALITY = 0.9

/** How long to wait for the browser to start printing after print(). */
export const PRINT_START_TIMEOUT_MS = 1500

/** Delay before releasing the pages once the browser is back on screen media. */
export const PRINT_RELEASE_DELAY_MS = 1000

/** Class on <html> while a document print is pending. */
export const PRINTING_DOCUMENT_CLASS = 'printing-document'

export interface PreparedPrint {
  /**
   * Opens the browser's print dialog for the prepared pages. Resolves true
   * once the browser started printing, false when it did not within
   * PRINT_START_TIMEOUT_MS: browsers may ignore print() that does not follow
   * a recent user action, so the caller should offer to print again from a
   * click. Throws when the browser refuses to print.
   */
  print(): Promise<boolean>
  /** Removes the rendered pages and releases their memory. Safe to call twice. */
  dispose(): void
}

export interface PreparePrintOptions {
  /** pdf.js `AnnotationMode` for printing (e.g. `ENABLE_STORAGE` to include form field values). */
  annotationMode?: number
  /** Render resolution in dots per inch; defaults to printDpi(pdf.numPages). */
  dpi?: number
  /** Called after each rendered page. */
  onProgress?: (done: number, total: number) => void
  /**
   * Aborts the preparation, including the page that is being rendered; the
   * promise then rejects with the abort reason once rendering has stopped.
   */
  signal?: AbortSignal
  /** Called when the pages are released, by dispose() or after printing. */
  onRelease?: () => void
}

/** Render resolution for a document with this many pages. */
export function printDpi(numPages: number): number {
  return numPages > LARGE_PRINT_PAGES ? LARGE_PRINT_DPI : PRINT_DPI
}

/** Render scale for a page of the given size (in PDF units), capped by the canvas limit. */
export function printScale(width: number, height: number, dpi: number = PRINT_DPI): number {
  const scale = dpi / 72
  const pixels = width * scale * height * scale
  return pixels > MAX_PRINT_CANVAS_PIXELS ? scale * Math.sqrt(MAX_PRINT_CANVAS_PIXELS / pixels) : scale
}

function canvasToBlob(canvas: HTMLCanvasElement, type: string, quality?: number): Promise<Blob> {
  return new Promise((resolve, reject) => {
    canvas.toBlob(blob => (blob ? resolve(blob) : reject(new Error('page image could not be created'))), type, quality)
  })
}

/** The page as PNG, or as JPEG when the page is photographic and JPEG is smaller. */
export async function pageImageBlob(canvas: HTMLCanvasElement): Promise<Blob> {
  const png = await canvasToBlob(canvas, 'image/png')
  if (png.size <= canvas.width * canvas.height * PHOTO_PNG_BYTES_PER_PIXEL) return png
  const jpeg = await canvasToBlob(canvas, 'image/jpeg', PRINT_JPEG_QUALITY)
  return jpeg.size < png.size ? jpeg : png
}

/**
 * Waits until the image can be painted; it must be decoded before printing
 * starts, or the browser may print an empty sheet. decode() can reject for
 * very large images; the load event is the fallback then.
 */
async function imageReady(img: HTMLImageElement): Promise<void> {
  if (typeof img.decode !== 'function') return
  try {
    await img.decode()
    return
  } catch {
    // Fall back to the load event below.
  }
  if (img.complete) {
    if (img.naturalWidth > 0) return
    throw new Error('page image could not be loaded')
  }
  await new Promise<void>((resolve, reject) => {
    img.addEventListener('load', () => resolve(), { once: true })
    img.addEventListener('error', () => reject(new Error('page image could not be loaded')), { once: true })
  })
}

/**
 * Renders every page of `pdf` into a hidden print container. Resolves with
 * the prepared print once all pages are ready; rejects, with nothing left
 * behind, when rendering fails or the preparation is aborted.
 */
export async function preparePrint(pdf: PDFDocumentProxy, options: PreparePrintOptions = {}): Promise<PreparedPrint> {
  const { annotationMode, onProgress, signal, onRelease } = options
  const dpi = options.dpi ?? printDpi(pdf.numPages)
  const container = document.createElement('div')
  container.dataset.printDocument = ''
  container.setAttribute('aria-hidden', 'true')
  const urls: string[] = []
  const printMedia = typeof window.matchMedia === 'function' ? window.matchMedia('print') : null

  // State of the last print() call (see the release rules at the top).
  let afterPrinted = false
  let sawPrintMedia = false
  let releaseTimer: ReturnType<typeof setTimeout> | undefined
  let disposed = false
  // print() calls still waiting for the browser to start printing. Each call
  // has its own entry, so a call that times out does not stop a later call
  // from seeing the start, and a start ends the wait of every pending call.
  const pendingCalls = new Set<{ started: boolean; wake: () => void }>()

  const markStarted = () => {
    for (const call of pendingCalls) {
      call.started = true
      call.wake()
    }
  }
  const releaseWhenDone = () => {
    clearTimeout(releaseTimer)
    if (sawPrintMedia && afterPrinted && !printMedia?.matches) {
      releaseTimer = setTimeout(dispose, PRINT_RELEASE_DELAY_MS)
    }
  }
  const onBeforePrint = () => markStarted()
  const onAfterPrint = () => {
    afterPrinted = true
    releaseWhenDone()
  }
  const onPrintMediaChange = (event: MediaQueryListEvent) => {
    if (event.matches) {
      sawPrintMedia = true
      markStarted()
    }
    releaseWhenDone()
  }

  function dispose() {
    if (disposed) return
    disposed = true
    clearTimeout(releaseTimer)
    for (const call of pendingCalls) call.wake()
    window.removeEventListener('beforeprint', onBeforePrint)
    window.removeEventListener('afterprint', onAfterPrint)
    printMedia?.removeEventListener('change', onPrintMediaChange)
    document.documentElement.classList.remove(PRINTING_DOCUMENT_CLASS)
    container.remove()
    for (const url of urls) URL.revokeObjectURL(url)
    urls.length = 0
    onRelease?.()
  }

  async function print(): Promise<boolean> {
    if (disposed) return false
    afterPrinted = false
    sawPrintMedia = false
    clearTimeout(releaseTimer)
    document.documentElement.classList.add(PRINTING_DOCUMENT_CLASS)
    let resolveCall = () => {}
    const startedOrTimedOut = new Promise<void>(resolve => {
      resolveCall = resolve
    })
    const call = {
      started: false,
      wake: () => {
        clearTimeout(timer)
        pendingCalls.delete(call)
        resolveCall()
      },
    }
    const timer = setTimeout(call.wake, PRINT_START_TIMEOUT_MS)
    pendingCalls.add(call)
    try {
      // Called before any await, so a click that called print() still
      // counts as the user action that allows the dialog.
      window.print()
    } catch (err) {
      call.wake()
      throw err
    }
    await startedOrTimedOut
    return call.started && !disposed
  }

  try {
    const total = pdf.numPages
    for (let pageNumber = 1; pageNumber <= total; pageNumber++) {
      signal?.throwIfAborted()
      const page = await pdf.getPage(pageNumber)
      try {
        // Aborted while the page loaded: do not start rendering it.
        signal?.throwIfAborted()
        const size = page.getViewport({ scale: 1 })
        const viewport = page.getViewport({ scale: printScale(size.width, size.height, dpi) })
        const canvas = document.createElement('canvas')
        canvas.width = Math.floor(viewport.width)
        canvas.height = Math.floor(viewport.height)
        const renderTask = page.render({ canvas, viewport, intent: 'print', annotationMode })
        const cancelRender = () => renderTask.cancel()
        signal?.addEventListener('abort', cancelRender)
        try {
          await renderTask.promise
          const url = URL.createObjectURL(await pageImageBlob(canvas))
          urls.push(url)
          const img = document.createElement('img')
          img.alt = ''
          img.src = url
          await imageReady(img)
          const sheet = document.createElement('div')
          sheet.appendChild(img)
          container.appendChild(sheet)
        } finally {
          signal?.removeEventListener('abort', cancelRender)
          // Release the pixel buffer right away; only the image is kept.
          canvas.width = 0
          canvas.height = 0
        }
      } finally {
        page.cleanup()
      }
      onProgress?.(pageNumber, total)
    }
    signal?.throwIfAborted()
  } catch (err) {
    dispose()
    // A cancelled render rejects with its own error; report the abort.
    throw signal?.aborted ? signal.reason : err
  }

  document.body.appendChild(container)
  window.addEventListener('beforeprint', onBeforePrint)
  window.addEventListener('afterprint', onAfterPrint)
  printMedia?.addEventListener('change', onPrintMediaChange)
  return {
    print: async () => {
      try {
        return await print()
      } catch (err) {
        dispose()
        throw err
      }
    },
    dispose,
  }
}
