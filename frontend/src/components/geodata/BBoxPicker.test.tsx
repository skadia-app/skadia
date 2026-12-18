import '@testing-library/jest-dom/vitest'
import { useState } from 'react'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ModalShell } from '@/components/ui/ModalShell'

type Handler = (e: unknown) => void

const mockState = vi.hoisted(() => ({
  style: { version: 8, sources: {}, layers: [] } as unknown,
  styleKey: 'offline:light:de',
  instances: [] as Array<{
    handlers: Record<string, Handler[]>
    data: Record<string, unknown>
    dragPan: { enable: ReturnType<typeof vi.fn>; disable: ReturnType<typeof vi.fn> }
    fitBounds: ReturnType<typeof vi.fn>
    resize: ReturnType<typeof vi.fn>
    setStyle: ReturnType<typeof vi.fn<() => void>>
    getSource: (id: string) => unknown
    emit: (key: string, e?: unknown) => void
  }>,
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    isLoading: false,
    layer: { key: 'offline' },
    style: mockState.style,
    styleKey: mockState.style ? mockState.styleKey : null,
    baseLayers: [],
    disabledLayers: [],
    isFallbackActive: false,
  }),
}))

vi.mock('@/lib/maplibre', () => {
  class MapMock {
    handlers: Record<string, Handler[]> = {}
    data: Record<string, unknown> = {}
    sources = new Set<string>()
    layers = new Set<string>()
    canvas = { style: { cursor: '' } }
    dragPan = { enable: vi.fn(), disable: vi.fn() }
    fitBounds = vi.fn()
    remove = vi.fn()
    resize = vi.fn()
    once(event: string, cb: Handler) {
      const once: Handler = args => {
        this.handlers[event] = this.handlers[event].filter(handler => handler !== once)
        cb(args)
      }
      this.on(event, once)
    }
    setStyle = vi.fn(() => {
      this.sources.clear()
      this.layers.clear()
      this.data = {}
    })
    constructor() {
      mockState.instances.push(this)
    }
    // on(event, cb) or on(event, layerId, cb); stored as "event" or "event:layer".
    on(event: string, a: string | Handler, b?: Handler) {
      const key = typeof a === 'string' ? `${event}:${a}` : event
      const cb = typeof a === 'string' ? b : a
      if (!cb) return
      if (!this.handlers[key]) this.handlers[key] = []
      this.handlers[key].push(cb)
    }
    emit(key: string, e: unknown = {}) {
      for (const cb of [...(this.handlers[key] ?? [])]) cb(e)
    }
    getCanvas() {
      return this.canvas
    }
    getBounds() {
      return { contains: () => true }
    }
    getSource(id: string) {
      if (!this.sources.has(id)) return undefined
      return {
        setData: (d: unknown) => {
          this.data[id] = d
        },
      }
    }
    addSource(id: string, spec: { data: unknown }) {
      this.sources.add(id)
      this.data[id] = spec.data
    }
    getLayer(id: string) {
      return this.layers.has(id) ? { id } : undefined
    }
    addLayer(spec: { id: string }) {
      this.layers.add(spec.id)
    }
  }
  return { Map: MapMock }
})

import BBoxPicker, {
  type BBox,
  bboxAreaSqDeg,
  clampBBox,
  formatCoordinate,
  parseCoordinate,
  validateBBox,
} from './BBoxPicker'

const DOLO: BBox = { min_lon: 11.3, min_lat: 46.2, max_lon: 12.4, max_lat: 46.9 }

function Controlled(props: { initial?: BBox | null; onChange?: (b: BBox | null) => void; disabled?: boolean }) {
  const [value, setValue] = useState<BBox | null>(props.initial ?? null)
  return (
    <>
      <BBoxPicker
        value={value}
        onChange={b => {
          setValue(b)
          props.onChange?.(b)
        }}
        areas={[{ id: 'a1', label: 'Gebiet A', bbox: { min_lon: 5, min_lat: 45, max_lon: 6, max_lat: 46 } }]}
        maxSqDeg={25}
        disabled={props.disabled}
      />
      <button type="button" onClick={() => setValue(DOLO)}>
        external
      </button>
    </>
  )
}

const field = (name: RegExp) => screen.getByRole('textbox', { name })
const west = () => field(/West/)
const south = () => field(/Süd/)
const east = () => field(/Ost/)
const north = () => field(/Nord/)

function lastMap() {
  const m = mockState.instances.at(-1)
  if (!m) throw new Error('no map')
  return m
}

describe('validateBBox', () => {
  it('accepts a rectangle within all limits', () => {
    expect(validateBBox(DOLO, 25)).toBeNull()
    expect(validateBBox({ min_lon: -180, min_lat: -85, max_lon: -175, max_lat: -80 }, 25)).toBeNull()
  })

  it('reports range for coordinates out of bounds or min not below max', () => {
    expect(validateBBox({ ...DOLO, min_lon: -180.1 }, 25)).toEqual({ rule: 'range' })
    expect(validateBBox({ ...DOLO, max_lat: 85.5 }, 25)).toEqual({ rule: 'range' })
    expect(validateBBox({ ...DOLO, min_lon: 12.4 }, 25)).toEqual({ rule: 'range' })
    expect(validateBBox({ ...DOLO, max_lat: 46 }, 25)).toEqual({ rule: 'range' })
    expect(validateBBox({ ...DOLO, max_lon: Number.NaN }, 25)).toEqual({ rule: 'range' })
  })

  it('reports side for a side under 0.05° and tolerates float noise at the limit', () => {
    expect(validateBBox({ ...DOLO, max_lon: 11.34 }, 25)).toEqual({ rule: 'side' })
    expect(validateBBox({ ...DOLO, max_lat: 46.24 }, 25)).toEqual({ rule: 'side' })
    // 11.30 − 11.25 is 0.04999… in binary floating point.
    expect(validateBBox({ ...DOLO, min_lon: 11.25, max_lon: 11.3 }, 25)).toBeNull()
  })

  it('reports area with the limit above maxSqDeg', () => {
    expect(validateBBox({ min_lon: 0, min_lat: 0, max_lon: 5, max_lat: 5 }, 25)).toBeNull()
    expect(validateBBox({ min_lon: 0, min_lat: 0, max_lon: 5.1, max_lat: 5 }, 25)).toEqual({
      rule: 'area',
      max_sq_deg: 25,
    })
  })
})

describe('clampBBox', () => {
  const box = (min_lon: number, min_lat: number, max_lon: number, max_lat: number): BBox => ({
    min_lon,
    min_lat,
    max_lon,
    max_lat,
  })

  it('keeps a rectangle that fits', () => {
    expect(clampBBox(box(10, 46, 12, 48), 25)).toEqual(box(10, 46, 12, 48))
  })

  it('shrinks a large rectangle to a square around its centre', () => {
    const c = clampBBox(box(0, 40, 20, 60), 25) as BBox
    expect(c).toEqual(box(7.5, 47.5, 12.5, 52.5))
    expect(validateBBox(c, 25)).toBeNull()
  })

  it('keeps a narrow side and shortens the long one', () => {
    const c = clampBBox(box(0, 50, 10, 54), 25) as BBox
    expect(c).toEqual(box(1.875, 50, 8.125, 54))
    expect(validateBBox(c, 25)).toBeNull()
  })

  it('stays within the limit when the side is no whole number', () => {
    const c = clampBBox(box(0, 0, 30, 30), 10) as BBox
    expect(bboxAreaSqDeg(c)).toBeLessThanOrEqual(10)
    expect(validateBBox(c, 10)).toBeNull()
  })

  it('cuts the latitude to the map range and drops a rectangle outside it', () => {
    expect(clampBBox(box(10, 84, 11, 86), 25)).toEqual(box(10, 84, 11, 85))
    expect(clampBBox(box(10, 86, 11, 88), 25)).toBeNull()
  })
})

describe('coordinate text', () => {
  it('parses comma and point decimals and a typographic minus', () => {
    expect(parseCoordinate('11,30')).toBe(11.3)
    expect(parseCoordinate(' 11.3 ')).toBe(11.3)
    expect(parseCoordinate('-5')).toBe(-5)
    expect(parseCoordinate('−5,5')).toBe(-5.5)
    expect(parseCoordinate(',5')).toBe(0.5)
  })

  it('rejects anything that is not a plain number', () => {
    for (const s of ['', 'abc', '1,2,3', '1.000,5', '1e3', '--1', '11°']) {
      expect(parseCoordinate(s)).toBeNull()
    }
  })

  it('formats per locale without grouping', () => {
    expect(formatCoordinate(11.3, 'de-DE')).toBe('11,3')
    expect(formatCoordinate(11.3, 'en-US')).toBe('11.3')
    expect(formatCoordinate(-1234.56789, 'de-DE')).toBe('-1234,5679')
  })
})

describe('BBoxPicker', () => {
  beforeEach(() => {
    mockState.instances = []
    mockState.styleKey = 'offline:light:de'
    mockState.style = { version: 8, sources: {}, layers: [] }
  })

  it('shows the value in the fields with the locale decimal comma', () => {
    render(<Controlled initial={DOLO} />)
    expect(west()).toHaveValue('11,3')
    expect(south()).toHaveValue('46,2')
    expect(east()).toHaveValue('12,4')
    expect(north()).toHaveValue('46,9')
    expect(screen.getByText(/Größe: 0,77 Quadratgrad \(höchstens 25\)/)).toBeInTheDocument()
  })

  it('keeps two significant digits for rectangles smaller than one square degree', () => {
    render(<Controlled initial={{ min_lon: 11, min_lat: 46, max_lon: 11.1, max_lat: 46.1 }} />)
    expect(screen.getByText(/Größe: 0,01 Quadratgrad \(höchstens 25\)/)).toBeInTheDocument()
  })

  it('emits a rectangle once all four fields parse, keeping the typed text', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled onChange={onChange} />)
    await user.type(west(), '11,30')
    await user.type(south(), '46,2')
    await user.type(east(), '12.4')
    expect(onChange).not.toHaveBeenCalled()
    expect(screen.getByText('Gib alle vier Koordinaten ein.')).toBeInTheDocument()
    await user.type(north(), '46,9')
    expect(onChange).toHaveBeenLastCalledWith(DOLO)
    // The typed text stays as typed (no reformat to "11,3").
    expect(west()).toHaveValue('11,30')
    expect(east()).toHaveValue('12.4')
  })

  it('fits the map to a typed rectangle on blur, once per rectangle', async () => {
    const user = userEvent.setup()
    render(<Controlled />)
    const map = mockState.instances[0]
    await user.type(west(), '11,3')
    await user.type(south(), '46,2')
    await user.type(east(), '12,4')
    await user.type(north(), '46,9')
    // One call from the initial fit to the existing areas.
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    await user.tab()
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
    expect(map.fitBounds).toHaveBeenLastCalledWith(
      [
        [11.3, 46.2],
        [12.4, 46.9],
      ],
      expect.objectContaining({ padding: 40, animate: true }),
    )
    await user.click(west())
    await user.tab()
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
  })

  it('does not fit an invalid typed rectangle', async () => {
    const user = userEvent.setup()
    render(<Controlled />)
    const map = mockState.instances[0]
    await user.type(west(), '200')
    await user.type(south(), '46,2')
    await user.type(east(), '201')
    await user.type(north(), '46,9')
    await user.tab()
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('refits a prefilled rectangle once the map has loaded', () => {
    render(<Controlled initial={DOLO} />)
    const map = mockState.instances[0]
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    map.emit('load')
    expect(map.resize).toHaveBeenCalled()
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
  })

  it('emits null when a field becomes incomplete or not a number', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled initial={DOLO} onChange={onChange} />)
    await user.clear(north())
    expect(onChange).toHaveBeenLastCalledWith(null)
    await user.type(north(), '4x')
    expect(north()).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByText('Gib eine Zahl ein, zum Beispiel 11,3.')).toBeInTheDocument()
    await user.clear(north())
    await user.type(north(), '46,9')
    expect(onChange).toHaveBeenLastCalledWith(DOLO)
  })

  it('rewrites the fields when the value changes from outside', async () => {
    const user = userEvent.setup()
    render(<Controlled />)
    expect(west()).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'external' }))
    expect(west()).toHaveValue('11,3')
    expect(north()).toHaveValue('46,9')
  })

  it('shows one message per broken rule', async () => {
    const user = userEvent.setup()
    const { unmount } = render(<Controlled initial={{ ...DOLO, max_lat: 86 }} />)
    expect(
      screen.getByText(/Die Länge muss zwischen −180 und 180 liegen, die Breite zwischen −85 und 85/),
    ).toBeInTheDocument()
    expect(west()).toHaveAttribute('aria-invalid', 'true')
    unmount()

    const second = render(<Controlled initial={{ ...DOLO, max_lon: 11.32 }} />)
    expect(screen.getByText('Jede Seite muss mindestens 0,05° lang sein.')).toBeInTheDocument()
    second.unmount()

    render(<Controlled initial={{ min_lon: 0, min_lat: 0, max_lon: 6, max_lat: 5 }} />)
    expect(screen.getByText('Der Ausschnitt ist 30 Quadratgrad groß, erlaubt sind höchstens 25.')).toBeInTheDocument()
    // Fixing the field clears the message.
    await user.clear(east())
    await user.type(east(), '5')
    expect(screen.queryByText(/Quadratgrad groß/)).not.toBeInTheDocument()
  })

  describe('fullscreen', () => {
    const enter = () => screen.getByRole('button', { name: 'Karte im Vollbild anzeigen' })
    const exit = () => screen.getByRole('button', { name: 'Vollbild beenden' })

    it('fills the viewport, resizes the map and leaves with the button, focus on the toggle', async () => {
      const user = userEvent.setup()
      render(<Controlled initial={DOLO} />)
      const map = lastMap()
      map.resize.mockClear()
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

      await user.click(enter())
      const box = screen.getByRole('dialog', { name: 'Karte im Vollbild' })
      expect(box).toHaveClass('fixed', 'inset-0')
      expect(exit()).toHaveAttribute('aria-pressed', 'true')
      expect(map.resize).toHaveBeenCalledTimes(1)
      // The size stays in view while the fields are behind the map.
      expect(within(box).getByText(/Größe: 0,77 Quadratgrad/)).toBeInTheDocument()

      await user.click(exit())
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(map.resize).toHaveBeenCalledTimes(2)
      expect(enter()).toHaveFocus()
    })

    it('draws and keeps the value binding in fullscreen', async () => {
      const onChange = vi.fn()
      const user = userEvent.setup()
      render(<Controlled onChange={onChange} />)
      const map = lastMap()
      act(() => map.emit('load'))
      await user.click(enter())
      await user.click(screen.getByRole('button', { name: 'Rechteck zeichnen' }))
      act(() => {
        map.emit('mousedown', { lngLat: { lng: 12.4, lat: 46.9 }, preventDefault: () => {} })
        map.emit('mousemove', { lngLat: { lng: 11.3, lat: 46.2 } })
        map.emit('mouseup')
      })
      expect(onChange).toHaveBeenLastCalledWith(DOLO)
      expect(map.data['bbox-picker-selection']).toBeDefined()

      await user.click(exit())
      expect(west()).toHaveValue('11,3')
    })

    it('ends on Escape without the dialog around it seeing the key', async () => {
      const outer = vi.fn()
      const dialogEscape = vi.fn()
      document.addEventListener('keydown', outer)
      const user = userEvent.setup()
      render(
        <div onKeyDown={e => e.key === 'Escape' && dialogEscape()}>
          <Controlled />
        </div>,
      )
      try {
        await user.click(enter())
        await user.keyboard('{Escape}')
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
        expect(enter()).toHaveFocus()
        expect(outer).not.toHaveBeenCalled()
        expect(dialogEscape).not.toHaveBeenCalled()

        // Out of fullscreen the key reaches the dialog again.
        await user.keyboard('{Escape}')
        expect(outer).toHaveBeenCalled()
        expect(dialogEscape).toHaveBeenCalled()
      } finally {
        document.removeEventListener('keydown', outer)
      }
    })

    it('leaves a modal dialog around the picker open on the first Escape', async () => {
      const onClose = vi.fn()
      const user = userEvent.setup()
      render(
        <ModalShell onClose={onClose} ariaLabel="Gebiet">
          <Controlled />
        </ModalShell>,
      )
      await user.click(enter())
      await user.keyboard('{Escape}')
      expect(onClose).not.toHaveBeenCalled()
      expect(screen.getByRole('dialog', { name: 'Gebiet' })).toBeInTheDocument()

      await user.keyboard('{Escape}')
      expect(onClose).toHaveBeenCalledTimes(1)
    })

    it('keeps Tab on the map while it is fullscreen', async () => {
      const user = userEvent.setup()
      render(<Controlled />)
      await user.click(enter())
      const box = screen.getByRole('dialog', { name: 'Karte im Vollbild' })
      for (let i = 0; i < 6; i++) {
        await user.tab()
        expect(box).toContainElement(document.activeElement as HTMLElement)
      }
    })

    it('is not offered without a map', () => {
      mockState.style = null
      render(<Controlled />)
      expect(screen.queryByRole('button', { name: 'Karte im Vollbild anzeigen' })).not.toBeInTheDocument()
    })
  })

  it('cancels a selection drag before replacing its style, then restores overlays without saving', () => {
    const onChange = vi.fn()
    const view = render(<Controlled initial={DOLO} onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    const originalSelection = map.data['bbox-picker-selection']
    act(() => {
      map.emit('mousedown:bbox-picker-selection-fill', {
        lngLat: { lng: 12, lat: 46.5 },
        preventDefault: vi.fn(),
      })
      map.emit('mousemove', { lngLat: { lng: 13, lat: 47 } })
    })
    expect(west()).toHaveValue('12,3')
    // Equal keys leave the active drag alone even with a new style object.
    mockState.style = { version: 8, sources: {}, layers: [] }
    view.rerender(<Controlled initial={DOLO} onChange={onChange} />)
    expect(map.setStyle).not.toHaveBeenCalled()
    expect(west()).toHaveValue('12,3')
    map.dragPan.enable.mockClear()
    const replaceStyle = map.setStyle.getMockImplementation()!
    map.setStyle.mockImplementation(() => {
      // Cancelling must restore panning and the old source before it is wiped.
      expect(map.dragPan.enable).toHaveBeenCalledOnce()
      expect(map.data['bbox-picker-selection']).toEqual(originalSelection)
      replaceStyle()
    })
    mockState.styleKey = 'offline:dark:de'
    view.rerender(<Controlled initial={DOLO} onChange={onChange} />)
    expect(map.setStyle).toHaveBeenCalledOnce()
    expect(map.getSource('bbox-picker-selection')).toBeUndefined()
    expect(west()).toHaveValue('11,3')
    act(() => {
      map.emit('style.load')
      map.emit('mouseup')
      window.dispatchEvent(new MouseEvent('mouseup'))
    })
    expect(map.data['bbox-picker-selection']).toEqual(originalSelection)
    expect(mockState.instances).toHaveLength(1)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('draw toggle switches dragPan off and on again', async () => {
    const user = userEvent.setup()
    render(<Controlled />)
    const map = lastMap()
    const toggle = screen.getByRole('button', { name: 'Rechteck zeichnen' })
    expect(toggle).toHaveAttribute('aria-pressed', 'false')
    map.dragPan.disable.mockClear()
    map.dragPan.enable.mockClear()

    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-pressed', 'true')
    expect(map.dragPan.disable).toHaveBeenCalled()
    expect(map.dragPan.enable).not.toHaveBeenCalled()

    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-pressed', 'false')
    expect(map.dragPan.enable).toHaveBeenCalled()
  })

  it('draws a rectangle by dragging in draw mode and leaves draw mode', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    await user.click(screen.getByRole('button', { name: 'Rechteck zeichnen' }))

    const preventDefault = vi.fn()
    act(() => {
      map.emit('mousedown', { lngLat: { lng: 12.40012, lat: 46.9 }, preventDefault })
      map.emit('mousemove', { lngLat: { lng: 11.29961, lat: 46.2 } })
    })
    // Fields follow the drag before the rectangle is finished.
    expect(west()).toHaveValue('11,3')
    expect(onChange).not.toHaveBeenCalled()
    act(() => map.emit('mouseup'))

    expect(preventDefault).toHaveBeenCalled()
    expect(onChange).toHaveBeenLastCalledWith(DOLO)
    expect(screen.getByRole('button', { name: 'Rechteck zeichnen' })).toHaveAttribute('aria-pressed', 'false')
    expect(map.dragPan.enable).toHaveBeenCalled()
    const handles = map.data['bbox-picker-handles'] as GeoJSON.FeatureCollection
    expect(handles.features).toHaveLength(4)
  })

  it('a click without dragging keeps the previous rectangle', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled initial={DOLO} onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    await user.click(screen.getByRole('button', { name: 'Rechteck zeichnen' }))
    act(() => {
      map.emit('mousedown', { lngLat: { lng: 1, lat: 1 }, preventDefault: () => {} })
      map.emit('mouseup')
    })
    expect(onChange).not.toHaveBeenCalled()
    expect(west()).toHaveValue('11,3')
    expect(screen.getByRole('button', { name: 'Rechteck zeichnen' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('moves a full-size selection by its grabbed point and releases it outside the map', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled initial={{ min_lon: 1.0123, min_lat: 2, max_lon: 6.0123, max_lat: 7 }} onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    const preventDefault = vi.fn()
    act(() => {
      map.emit('mousedown:bbox-picker-selection-fill', { lngLat: { lng: 2, lat: 6 }, preventDefault })
      map.emit('mousemove', { lngLat: { lng: 4, lat: 7 } })
    })
    expect(preventDefault).toHaveBeenCalled()
    expect(west()).toHaveValue('3,0123')
    expect(onChange).not.toHaveBeenCalled()
    act(() => {
      window.dispatchEvent(new MouseEvent('mouseup'))
    })
    expect(onChange).toHaveBeenCalledWith({ min_lon: 3.0123, min_lat: 3, max_lon: 8.0123, max_lat: 8 })
    expect(map.dragPan.enable).toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Karte im Vollbild anzeigen' }))
    act(() => {
      map.emit('touchstart:bbox-picker-selection-fill', { lngLat: { lng: 4, lat: 7 }, preventDefault })
      map.emit('touchmove', { lngLat: { lng: 180, lat: 85 } })
      map.emit('touchend')
    })
    expect(onChange).toHaveBeenLastCalledWith({ min_lon: 175, min_lat: 80, max_lon: 180, max_lat: 85 })
    await user.keyboard('{Escape}')
    expect(west()).toHaveValue('175')
    expect(north()).toHaveValue('85')
  })

  it('ignores a secondary button and restores the original fields and panning on cancellation', () => {
    const onChange = vi.fn()
    render(<Controlled initial={DOLO} onChange={onChange} />)
    const map = lastMap()
    const preventDefault = vi.fn()
    const start = { lngLat: { lng: 12, lat: 46.5 }, preventDefault }
    act(() => {
      map.emit('load')
      map.emit('mousedown:bbox-picker-selection-fill', { ...start, originalEvent: { button: 2 } })
    })
    expect(preventDefault).not.toHaveBeenCalled()
    map.dragPan.enable.mockClear()
    act(() => {
      map.emit('touchstart:bbox-picker-selection-fill', start)
      map.emit('touchmove', { lngLat: { lng: 13, lat: 47 } })
      map.emit('touchcancel')
      map.emit('touchend')
    })
    expect(west()).toHaveValue('11,3')
    expect(onChange).not.toHaveBeenCalled()
    expect(map.dragPan.enable).toHaveBeenCalled()
  })

  it('resizes from a corner handle while the opposite corner stays', () => {
    const onChange = vi.fn()
    render(<Controlled initial={DOLO} onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    map.dragPan.disable.mockClear()
    act(() => {
      map.emit('mousedown:bbox-picker-handles-circle', {
        features: [{ properties: { corner: 'ne' } }],
        lngLat: { lng: 12.4, lat: 46.9 },
        preventDefault: () => {},
      })
    })
    expect(map.dragPan.disable).toHaveBeenCalled()
    act(() => {
      map.emit('mousedown:bbox-picker-selection-fill', { lngLat: { lng: 12.4, lat: 46.9 }, preventDefault: vi.fn() })
      map.emit('mousemove', { lngLat: { lng: 12.6, lat: 47.1 } })
      map.emit('mouseup')
    })
    expect(onChange).toHaveBeenLastCalledWith({ min_lon: 11.3, min_lat: 46.2, max_lon: 12.6, max_lat: 47.1 })
    expect(map.dragPan.enable).toHaveBeenCalled()
  })

  it('clamps a drawn rectangle to the allowed latitude', async () => {
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled onChange={onChange} />)
    const map = lastMap()
    act(() => map.emit('load'))
    await user.click(screen.getByRole('button', { name: 'Rechteck zeichnen' }))
    act(() => {
      map.emit('mousedown', { lngLat: { lng: 10, lat: 80 }, preventDefault: () => {} })
      map.emit('mousemove', { lngLat: { lng: 12, lat: 89 } })
      map.emit('mouseup')
    })
    expect(onChange).toHaveBeenLastCalledWith({ min_lon: 10, min_lat: 80, max_lon: 12, max_lat: 85 })
  })

  it('draws the existing areas as outlines', () => {
    render(<Controlled />)
    const map = lastMap()
    act(() => map.emit('load'))
    const areas = map.data['bbox-picker-areas'] as GeoJSON.FeatureCollection
    expect(areas.features).toHaveLength(1)
    expect(areas.features[0].properties).toEqual({ id: 'a1', label: 'Gebiet A' })
  })

  it('disabled: fields and draw toggle are off, handles ignore drags', () => {
    const onChange = vi.fn()
    render(<Controlled initial={DOLO} onChange={onChange} disabled />)
    for (const f of [west(), south(), east(), north()]) expect(f).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Rechteck zeichnen' })).toBeDisabled()
    const map = lastMap()
    act(() => map.emit('load'))
    expect((map.data['bbox-picker-handles'] as GeoJSON.FeatureCollection).features).toHaveLength(0)
    act(() => {
      map.emit('mousedown:bbox-picker-handles-circle', {
        features: [{ properties: { corner: 'ne' } }],
        lngLat: { lng: 12.4, lat: 46.9 },
        preventDefault: () => {},
      })
      map.emit('mousemove', { lngLat: { lng: 13, lat: 47 } })
      map.emit('mouseup')
    })
    expect(onChange).not.toHaveBeenCalled()
  })

  it('English: point decimals in the fields, comma input still accepted', async () => {
    await act(async () => {
      await i18n.changeLanguage('en')
    })
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled initial={DOLO} onChange={onChange} />)
    const w = screen.getByRole('textbox', { name: /West/ })
    expect(w).toHaveValue('11.3')
    await user.clear(w)
    await user.type(w, '11,5')
    expect(onChange).toHaveBeenLastCalledWith({ ...DOLO, min_lon: 11.5 })
  })

  it('without a base style the fields still work and the map waits', async () => {
    mockState.style = null
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Controlled onChange={onChange} />)
    expect(mockState.instances).toHaveLength(0)
    expect(screen.getByText('Karte lädt …')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Rechteck zeichnen' })).not.toBeInTheDocument()
    await user.type(west(), '11,3')
    await user.type(south(), '46,2')
    await user.type(east(), '12,4')
    await user.type(north(), '46,9')
    expect(onChange).toHaveBeenLastCalledWith(DOLO)
  })
})
