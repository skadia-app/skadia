import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { testTileAddress } from './tileTest'

// Synthetic one-pixel PNG. DOM tests simulate the browser's image decode events.
const PNG = Uint8Array.from(
  atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgYGD4DwABBAEAX+XDSwAAAABJRU5ErkJggg=='),
  character => character.charCodeAt(0),
)
const TEMPLATE = 'https://tiles.example.org/{z}/{x}/{y}.png'
const TILE = { z: 2, x: 1, y: 1 }

describe('tile image decoding', () => {
  const fetchMock = vi.fn()
  const images: HTMLImageElement[] = []
  let outcome: 'load' | 'error' | 'pending'

  beforeEach(() => {
    images.length = 0
    outcome = 'load'
    fetchMock.mockReset().mockResolvedValue(new Response(PNG, { headers: { 'content-type': 'image/png' } }))
    vi.stubGlobal('fetch', fetchMock)
    vi.stubGlobal('createImageBitmap', undefined)
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL = vi.fn(() => 'blob:decode-tile')
        static revokeObjectURL = vi.fn()
      },
    )
    vi.stubGlobal(
      'Image',
      vi.fn(function () {
        const element = document.createElement('img')
        images.push(element)
        vi.spyOn(element, 'removeAttribute')
        Object.defineProperty(element, 'src', {
          set: () => {
            if (outcome !== 'pending') queueMicrotask(() => element.dispatchEvent(new Event(outcome)))
          },
        })
        return element
      }),
    )
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  function expectReleased() {
    expect(URL.revokeObjectURL).toHaveBeenCalledExactlyOnceWith('blob:decode-tile')
    expect(images[0].removeAttribute).toHaveBeenCalledWith('src')
    expect(images[0].onload).toBeNull()
    expect(images[0].onerror).toBeNull()
  }

  it('accepts a PNG through the image-element fallback and releases its temporary URL', async () => {
    const result = await testTileAddress(TEMPLATE, TILE, 256, new AbortController().signal)
    expect(result?.kind).toBe('image')
    const blob = vi.mocked(URL.createObjectURL).mock.calls[0][0] as Blob
    expect(blob.type).toBe('image/png')
    expect(new Uint8Array(await blob.arrayBuffer())).toEqual(PNG)
    expectReleased()
  })

  it('reports an image decode failure and releases its temporary URL', async () => {
    outcome = 'error'
    const result = await testTileAddress(TEMPLATE, TILE, 256, new AbortController().signal)
    expect(result?.kind).toBe('no_image')
    expectReleased()
  })

  it('stops a pending fallback decode and releases its temporary URL when cancelled', async () => {
    outcome = 'pending'
    const controller = new AbortController()
    const result = testTileAddress(TEMPLATE, TILE, 256, controller.signal)
    await vi.waitFor(() => expect(images).toHaveLength(1))
    controller.abort()
    expect(await result).toBeNull()
    expectReleased()
  })

  it('reports a timeout during fallback decoding as unreachable and releases its URL', async () => {
    vi.useFakeTimers()
    try {
      outcome = 'pending'
      const result = testTileAddress(TEMPLATE, TILE, 256, new AbortController().signal)
      await vi.advanceTimersByTimeAsync(0)
      expect(images).toHaveLength(1)
      await vi.advanceTimersByTimeAsync(15_000)
      expect((await result)?.kind).toBe('unreachable')
      expectReleased()
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps using createImageBitmap when available and closes the bitmap', async () => {
    const close = vi.fn()
    const decode = vi.fn().mockResolvedValue({ close })
    vi.stubGlobal('createImageBitmap', decode)
    const result = await testTileAddress(TEMPLATE, TILE, 256, new AbortController().signal)
    expect(result?.kind).toBe('image')
    expect(decode).toHaveBeenCalledOnce()
    expect(close).toHaveBeenCalledOnce()
    expect(images).toHaveLength(0)
    expect(URL.createObjectURL).not.toHaveBeenCalled()
  })
})
