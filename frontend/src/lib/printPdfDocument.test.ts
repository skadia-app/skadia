import { readFileSync } from 'node:fs'
import path from 'node:path'
import type { PDFDocumentProxy } from 'pdfjs-dist'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  LARGE_PRINT_DPI,
  LARGE_PRINT_PAGES,
  MAX_PRINT_CANVAS_PIXELS,
  PRINT_DPI,
  PRINT_JPEG_QUALITY,
  PRINT_RELEASE_DELAY_MS,
  PRINT_START_TIMEOUT_MS,
  PRINTING_DOCUMENT_CLASS,
  pageImageBlob,
  preparePrint,
  printDpi,
  printScale,
} from './printPdfDocument'

function fakePdf(pages: Array<{ width: number; height: number }>, onRender?: (page: number) => Promise<void>) {
  const cleaned: number[] = []
  const scales: number[] = []
  const cancels: number[] = []
  const pdf = {
    numPages: pages.length,
    getPage: async (n: number) => ({
      getViewport: ({ scale }: { scale: number }) => {
        if (scale !== 1) scales.push(scale)
        return { width: pages[n - 1].width * scale, height: pages[n - 1].height * scale }
      },
      render: () => {
        // Like pdf.js, cancel() rejects the render promise.
        let reject: (err: Error) => void = () => {}
        const cancelled = new Promise<never>((_, r) => {
          reject = r
        })
        cancelled.catch(() => {})
        return {
          promise: Promise.race([onRender ? onRender(n) : Promise.resolve(), cancelled]),
          cancel: () => {
            cancels.push(n)
            reject(new Error('Rendering cancelled'))
          },
        }
      },
      cleanup: () => {
        cleaned.push(n)
        return true
      },
    }),
  }
  return { pdf: pdf as unknown as PDFDocumentProxy, cleaned, scales, cancels }
}

const a4 = { width: 595, height: 842 }

function leftovers() {
  return {
    container: document.body.querySelector('[data-print-document]'),
    printing: document.documentElement.classList.contains(PRINTING_DOCUMENT_CLASS),
  }
}

/** matchMedia('print') that the test switches like a browser entering and leaving print layout. */
function fakePrintMedia() {
  const listeners = new Set<(event: MediaQueryListEvent) => void>()
  const mql = {
    matches: false,
    addEventListener: (_: string, fn: (event: MediaQueryListEvent) => void) => listeners.add(fn),
    removeEventListener: (_: string, fn: (event: MediaQueryListEvent) => void) => listeners.delete(fn),
  }
  window.matchMedia = vi.fn(() => mql as unknown as MediaQueryList)
  return {
    set(matches: boolean) {
      mql.matches = matches
      for (const fn of [...listeners]) fn({ matches } as MediaQueryListEvent)
    },
    listeners,
  }
}

let urls = 0
const originalMatchMedia = window.matchMedia
beforeEach(() => {
  urls = 0
  URL.createObjectURL = vi.fn(() => `blob:${window.location.origin}/page-${++urls}`)
  URL.revokeObjectURL = vi.fn()
  vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation(cb => cb(new Blob(['png'], { type: 'image/png' })))
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  window.matchMedia = originalMatchMedia
  document.documentElement.classList.remove(PRINTING_DOCUMENT_CLASS)
  for (const el of document.querySelectorAll('[data-print-document]')) el.remove()
})

describe('print resolution', () => {
  it('renders at 150 dpi and caps very large pages', () => {
    expect(printScale(595, 842)).toBeCloseTo(150 / 72)
    const scale = printScale(5000, 5000)
    expect(5000 * scale * 5000 * scale).toBeLessThanOrEqual(MAX_PRINT_CANVAS_PIXELS + 1)
  })

  it('lowers the resolution above the page threshold', () => {
    expect(printDpi(LARGE_PRINT_PAGES)).toBe(PRINT_DPI)
    expect(printDpi(LARGE_PRINT_PAGES + 1)).toBe(LARGE_PRINT_DPI)
    expect(LARGE_PRINT_DPI).toBeLessThan(PRINT_DPI)
  })

  it('renders long documents at the lower resolution', async () => {
    vi.spyOn(window, 'print').mockImplementation(() => {})
    const { pdf, scales } = fakePdf(Array.from({ length: LARGE_PRINT_PAGES + 1 }, () => a4))
    const prepared = await preparePrint(pdf)
    expect(new Set(scales)).toEqual(new Set([LARGE_PRINT_DPI / 72]))
    prepared.dispose()
  })
})

describe('page images', () => {
  it('keeps text pages as PNG and stores photographic pages as JPEG when smaller', async () => {
    const canvas = document.createElement('canvas')
    canvas.width = 10
    canvas.height = 10
    const toBlob = vi.spyOn(HTMLCanvasElement.prototype, 'toBlob')

    toBlob.mockImplementation((cb, type) => cb(new Blob(['x'.repeat(50)], { type })))
    expect((await pageImageBlob(canvas)).type).toBe('image/png')
    expect(toBlob).toHaveBeenCalledTimes(1)

    toBlob.mockReset()
    toBlob.mockImplementation((cb, type) => cb(new Blob(['x'.repeat(type === 'image/png' ? 400 : 80)], { type })))
    expect((await pageImageBlob(canvas)).type).toBe('image/jpeg')
    expect(toBlob).toHaveBeenLastCalledWith(expect.any(Function), 'image/jpeg', PRINT_JPEG_QUALITY)

    toBlob.mockReset()
    toBlob.mockImplementation((cb, type) => cb(new Blob(['x'.repeat(type === 'image/png' ? 400 : 500)], { type })))
    expect((await pageImageBlob(canvas)).type).toBe('image/png')
  })

  it('falls back to the load event when decoding ahead of time fails', async () => {
    vi.spyOn(window, 'print').mockImplementation(() => {})
    const decode = vi.fn(() => Promise.reject(new Error('image too large to decode')))
    Object.defineProperty(HTMLImageElement.prototype, 'decode', { value: decode, configurable: true })
    try {
      const done = preparePrint(fakePdf([a4]).pdf)
      await vi.waitFor(() => expect(decode).toHaveBeenCalled())
      const img = (decode.mock.contexts as HTMLImageElement[])[0]
      img.dispatchEvent(new Event('load'))
      const prepared = await done
      expect(document.querySelectorAll('[data-print-document] img')).toHaveLength(1)
      prepared.dispose()
    } finally {
      delete (HTMLImageElement.prototype as { decode?: unknown }).decode
    }
  })
})

describe('preparePrint', () => {
  it('prints one image per page', async () => {
    const print = vi.spyOn(window, 'print').mockImplementation(() => {
      expect(leftovers()).toEqual({ container: expect.anything(), printing: true })
      window.dispatchEvent(new Event('beforeprint'))
    })
    const progress: Array<[number, number]> = []
    const { pdf, cleaned } = fakePdf([a4, { width: 842, height: 595 }, { width: 300, height: 200 }])

    const prepared = await preparePrint(pdf, { onProgress: (done, total) => progress.push([done, total]) })
    // Prepared but not yet printing: the container is there, the page is not switched.
    expect(leftovers()).toEqual({ container: expect.anything(), printing: false })
    expect(await prepared.print()).toBe(true)

    expect(print).toHaveBeenCalledTimes(1)
    const images = [...document.querySelectorAll<HTMLImageElement>('[data-print-document] > div > img')]
    expect(images.map(img => img.getAttribute('src'))).toEqual(
      [1, 2, 3].map(n => `blob:${window.location.origin}/page-${n}`),
    )
    expect(progress).toEqual([
      [1, 3],
      [2, 3],
      [3, 3],
    ])
    expect(cleaned).toEqual([1, 2, 3])

    prepared.dispose()
    expect(leftovers()).toEqual({ container: null, printing: false })
    expect(URL.revokeObjectURL).toHaveBeenCalledTimes(3)
  })

  it('keeps the pages after afterprint alone, until the browser has left print layout', async () => {
    vi.useFakeTimers()
    const media = fakePrintMedia()
    const onRelease = vi.fn()
    vi.spyOn(window, 'print').mockImplementation(() => {
      window.dispatchEvent(new Event('beforeprint'))
      // Some browsers report the end of printing before the print sheet ran.
      window.dispatchEvent(new Event('afterprint'))
    })
    const prepared = await preparePrint(fakePdf([a4]).pdf, { onRelease })
    expect(await prepared.print()).toBe(true)

    await vi.advanceTimersByTimeAsync(60_000)
    expect(leftovers()).toEqual({ container: expect.anything(), printing: true })
    expect(onRelease).not.toHaveBeenCalled()

    // The print sheet renders later: print media on, then back to screen.
    media.set(true)
    media.set(false)
    await vi.advanceTimersByTimeAsync(PRINT_RELEASE_DELAY_MS - 1)
    expect(leftovers().container).not.toBeNull()
    await vi.advanceTimersByTimeAsync(1)
    expect(leftovers()).toEqual({ container: null, printing: false })
    expect(onRelease).toHaveBeenCalledTimes(1)
    expect(media.listeners.size).toBe(0)
  })

  it('releases the pages after the browser printed and returned to screen', async () => {
    vi.useFakeTimers()
    const media = fakePrintMedia()
    vi.spyOn(window, 'print').mockImplementation(() => {
      window.dispatchEvent(new Event('beforeprint'))
      media.set(true)
      media.set(false)
      window.dispatchEvent(new Event('afterprint'))
    })
    const prepared = await preparePrint(fakePdf([a4]).pdf)
    expect(await prepared.print()).toBe(true)
    await vi.advanceTimersByTimeAsync(PRINT_RELEASE_DELAY_MS)
    expect(leftovers()).toEqual({ container: null, printing: false })
  })

  it('keeps the pages when the browser never reports print layout or afterprint', async () => {
    vi.useFakeTimers()
    fakePrintMedia()
    vi.spyOn(window, 'print').mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    const prepared = await preparePrint(fakePdf([a4]).pdf)
    expect(await prepared.print()).toBe(true)
    await vi.advanceTimersByTimeAsync(10 * 60_000)
    expect(leftovers()).toEqual({ container: expect.anything(), printing: true })
    prepared.dispose()
    expect(leftovers()).toEqual({ container: null, printing: false })
  })

  it('reports a print the browser did not start, and can print again', async () => {
    vi.useFakeTimers()
    const print = vi.spyOn(window, 'print').mockImplementation(() => {})
    const prepared = await preparePrint(fakePdf([a4]).pdf)

    const first = prepared.print()
    await vi.advanceTimersByTimeAsync(PRINT_START_TIMEOUT_MS)
    expect(await first).toBe(false)
    expect(leftovers().container).not.toBeNull()

    print.mockImplementation(() => window.dispatchEvent(new Event('beforeprint')))
    expect(await prepared.print()).toBe(true)
    expect(print).toHaveBeenCalledTimes(2)
    prepared.dispose()
  })

  it('lets every pending print() see the start, also after an earlier one timed out', async () => {
    vi.useFakeTimers()
    vi.spyOn(window, 'print').mockImplementation(() => {})
    const prepared = await preparePrint(fakePdf([a4]).pdf)
    const settled = (promise: Promise<boolean>) => {
      const state: { value?: boolean } = {}
      void promise.then(value => {
        state.value = value
      })
      return state
    }

    // Two calls waiting at once: one start ends both waits.
    const a = settled(prepared.print())
    const b = settled(prepared.print())
    window.dispatchEvent(new Event('beforeprint'))
    await vi.advanceTimersByTimeAsync(0)
    expect(a.value).toBe(true)
    expect(b.value).toBe(true)

    // The first call times out while the second still waits; the start
    // then ends the second wait right away.
    const first = settled(prepared.print())
    await vi.advanceTimersByTimeAsync(PRINT_START_TIMEOUT_MS - 500)
    const second = settled(prepared.print())
    await vi.advanceTimersByTimeAsync(500)
    expect(first.value).toBe(false)
    expect(second.value).toBeUndefined()
    window.dispatchEvent(new Event('beforeprint'))
    await vi.advanceTimersByTimeAsync(0)
    expect(second.value).toBe(true)
    prepared.dispose()
  })

  it('counts a start reported shortly after print() returns', async () => {
    vi.useFakeTimers()
    vi.spyOn(window, 'print').mockImplementation(() => {
      setTimeout(() => window.dispatchEvent(new Event('beforeprint')), 200)
    })
    const prepared = await preparePrint(fakePdf([a4]).pdf)
    const started = prepared.print()
    await vi.advanceTimersByTimeAsync(200)
    expect(await started).toBe(true)
    prepared.dispose()
  })

  it('leaves nothing behind when a page fails to render', async () => {
    const print = vi.spyOn(window, 'print').mockImplementation(() => {})
    const { pdf } = fakePdf([a4, a4], async n => {
      if (n === 2) throw new Error('broken page')
    })
    await expect(preparePrint(pdf)).rejects.toThrow('broken page')
    expect(print).not.toHaveBeenCalled()
    expect(leftovers()).toEqual({ container: null, printing: false })
    expect(URL.revokeObjectURL).toHaveBeenCalledTimes(1)
  })

  it('cancels the page being rendered when aborted', async () => {
    const controller = new AbortController()
    const onRelease = vi.fn()
    // Page 1 renders until it is cancelled.
    let rendering = false
    const { pdf, cancels } = fakePdf([a4, a4], () => {
      rendering = true
      return new Promise<void>(() => {})
    })
    const done = preparePrint(pdf, { signal: controller.signal, onRelease })
    await vi.waitFor(() => expect(rendering).toBe(true))
    controller.abort()
    await expect(done).rejects.toMatchObject({ name: 'AbortError' })
    expect(cancels).toEqual([1])
    expect(onRelease).toHaveBeenCalledTimes(1)
    expect(leftovers()).toEqual({ container: null, printing: false })
  })

  it('does not render a page when aborted while it loads', async () => {
    const controller = new AbortController()
    const render = vi.fn()
    const cleanup = vi.fn()
    const pageLoad: { release?: () => void } = {}
    const pdf = {
      numPages: 2,
      getPage: () =>
        new Promise(resolve => {
          pageLoad.release = () => resolve({ getViewport: () => ({ width: 1, height: 1 }), render, cleanup })
        }),
    } as unknown as PDFDocumentProxy
    const done = preparePrint(pdf, { signal: controller.signal })
    await vi.waitFor(() => expect(pageLoad.release).toBeDefined())
    controller.abort()
    pageLoad.release?.()
    await expect(done).rejects.toMatchObject({ name: 'AbortError' })
    expect(render).not.toHaveBeenCalled()
    expect(cleanup).toHaveBeenCalledTimes(1)
    expect(leftovers()).toEqual({ container: null, printing: false })
  })

  it('stops when aborted and when the browser refuses to print', async () => {
    const controller = new AbortController()
    const { pdf } = fakePdf([a4, a4], async n => {
      if (n === 1) controller.abort()
    })
    const print = vi.spyOn(window, 'print').mockImplementation(() => {
      throw new Error('printing is disabled')
    })
    await expect(preparePrint(pdf, { signal: controller.signal })).rejects.toThrow()
    expect(print).not.toHaveBeenCalled()
    expect(leftovers()).toEqual({ container: null, printing: false })

    const prepared = await preparePrint(fakePdf([a4]).pdf)
    await expect(prepared.print()).rejects.toThrow('printing is disabled')
    expect(leftovers()).toEqual({ container: null, printing: false })
  })

  it('keeps the print container out of the screen layout', () => {
    const css = readFileSync(path.join(process.cwd(), 'src', 'index.css'), 'utf8')
    expect(css).toMatch(/\[data-print-document\]\s*\{\s*display:\s*none;/)
    expect(css).toMatch(
      new RegExp(`@media print[\\s\\S]*html\\.${PRINTING_DOCUMENT_CLASS} body > :not\\(\\[data-print-document\\]\\)`),
    )
  })
})
