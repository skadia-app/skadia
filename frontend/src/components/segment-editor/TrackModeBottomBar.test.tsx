import { act, fireEvent, render, screen } from '@testing-library/react'
import { createRef, useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { IndexRange } from '@/hooks/useRangeBrush'
import { TrackModeBottomBar, type TrackPoint } from './TrackModeBottomBar'

type Handler = (event: object) => void

/** Stands in for the chart, which needs a canvas. */
const chart = vi.hoisted(() => ({
  element: null as HTMLElement | null,
  handlers: new Map<string, Handler>(),
  dispatchAction: vi.fn(),
}))
vi.mock('echarts/core', () => {
  const events = {
    on: (event: string, handler: Handler) => chart.handlers.set(event, handler),
    off: (event: string) => chart.handlers.delete(event),
  }
  return {
    use: vi.fn(),
    graphic: { LinearGradient: class {} },
    init: (element: HTMLElement) => {
      chart.element = element
      return {
        ...events,
        getZr: () => events,
        getDom: () => element,
        setOption: vi.fn(),
        resize: vi.fn(),
        dispose: vi.fn(),
        isDisposed: () => false,
        containPixel: () => true,
        // One pixel is a tenth of a kilometre.
        convertFromPixel: (_: object, x: number) => x / 10,
        dispatchAction: chart.dispatchAction,
      }
    },
  }
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const KM_PER_DEGREE = 111.19
/** One point per kilometre to the north. */
const track: TrackPoint[] = Array.from({ length: 11 }, (_, i) => ({ lng: 12, lat: i / KM_PER_DEGREE, elevation: i }))
const onCommitRange = vi.fn()
const onHover = vi.fn()

function Bar({ trackPoints = track }: { trackPoints?: TrackPoint[] }) {
  const [range, setRange] = useState<IndexRange>([0, 10])
  return (
    <TrackModeBottomBar
      trackPoints={trackPoints}
      range={range}
      onRangeChange={setRange}
      onCommitRange={onCommitRange}
      onReverse={vi.fn()}
      onReset={() => setRange([0, 10])}
      onResetAll={vi.fn()}
      onHover={onHover}
      onSave={vi.fn()}
      saving={false}
      details={{ name: '', open: false, onToggle: vi.fn(), buttonRef: createRef() }}
    />
  )
}

const drag = (from: number, to: number) =>
  act(() => chart.handlers.get('brushEnd')!({ areas: [{ coordRange: [from, to] }] }))
const values = () => screen.getAllByRole('slider').map(thumb => Number(thumb.getAttribute('aria-valuenow')))
const zoomButton = () => screen.queryByRole('button', { name: 'Zoom zurück' })
const lastZoom = () =>
  chart.dispatchAction.mock.calls
    .map(([action]) => action)
    .filter(action => action.type === 'dataZoom')
    .at(-1)

describe('TrackModeBottomBar', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe() {}
        disconnect() {}
      },
    )
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })

  it('selects what was dragged in the profile, zooms to it, and resets both together', () => {
    render(<Bar />)
    drag(2.1, 6.9)
    expect(values()).toEqual([2, 7])
    expect(onCommitRange).toHaveBeenCalledWith([2, 7])
    expect(lastZoom().start).toBeGreaterThan(0)
    expect(zoomButton()).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Auswahl zurücksetzen' }))
    expect(values()).toEqual([0, 10])
    expect(lastZoom()).toMatchObject({ start: 0, end: 100 })
    expect(zoomButton()).toBeNull()
  })

  it('offers no way back where nothing is zoomed', () => {
    render(<Bar />)
    drag(0, 10)
    expect(zoomButton()).toBeNull()
  })

  it('shows a new track as a whole', () => {
    const { rerender } = render(<Bar />)
    drag(2, 7)
    rerender(<Bar trackPoints={[...track].reverse()} />)
    expect(zoomButton()).toBeNull()
  })

  it('takes the point on the map away when the finger leaves the profile', () => {
    vi.useFakeTimers()
    render(<Bar />)
    chart.handlers.get('mousemove')!({ offsetX: 40, offsetY: 10 })
    expect(onHover).toHaveBeenLastCalledWith(4)
    fireEvent.touchEnd(chart.element!)
    vi.runAllTimers()
    expect(onHover).toHaveBeenLastCalledWith(null)
    expect(chart.dispatchAction).toHaveBeenCalledWith({ type: 'hideTip' })
  })

  it('stops at the ends of the track with the keyboard', () => {
    render(<Bar />)
    fireEvent.keyDown(screen.getAllByRole('slider')[0], { key: 'ArrowLeft' })
    expect(onCommitRange).toHaveBeenLastCalledWith([0, 10])
  })
})
