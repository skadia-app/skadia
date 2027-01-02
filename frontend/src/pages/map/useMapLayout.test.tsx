import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useMapLayout } from './useMapLayout'

// Left edge of the view modes and right edges of both rows with layer buttons.
const place = { viewModes: 0, fullRow: 0, collapsedRow: 0 }
const box = (left: number, right: number) => (element: HTMLElement | null) => {
  if (element) element.getBoundingClientRect = () => ({ left, right, width: right - left }) as DOMRect
}

const at = (ref: { current: HTMLDivElement | null }, left: number, right: number) => (e: HTMLDivElement | null) => {
  box(left, right)(e)
  ref.current = e
}

function Layout() {
  const { baseStylesFullRowRef, collapsedRowRef, viewModeGroupRef, baseStylesCollapsed, viewModesCollapsed } =
    useMapLayout()
  return (
    <>
      <div ref={at(baseStylesFullRowRef, 16, place.fullRow)} />
      {baseStylesCollapsed && (
        <div>
          <div ref={at(collapsedRowRef, 16, place.collapsedRow)} />
        </div>
      )}
      <div ref={at(viewModeGroupRef, place.viewModes, place.viewModes + 220)} />
      <output>{viewModesCollapsed ? 'menu' : 'in one row'}</output>
    </>
  )
}

type Rect = { left: number; top: number; width: number; height: number }

function SearchLayout({ map, buttons, search }: { map: Rect; buttons: Rect; search: Rect }) {
  const { mapRelativeRef, topButtonsRef, topAreaRef, searchRef, searchTopPx, panelsTopPx, searchFits, topButtonsFit } =
    useMapLayout()
  const at = (ref: { current: HTMLDivElement | null }, r: Rect) => (e: HTMLDivElement | null) => {
    if (e) {
      e.getBoundingClientRect = () => ({ ...r, right: r.left + r.width, bottom: r.top + r.height }) as DOMRect
      Object.defineProperty(e, 'clientWidth', { value: r.width, configurable: true })
    }
    ref.current = e
  }
  return (
    <div ref={at(mapRelativeRef, map)}>
      <div ref={at(topButtonsRef, buttons)} />
      <div ref={at(topAreaRef, search)}>
        <div ref={at(searchRef, search)} />
      </div>
      <output>{searchFits ? `${searchTopPx} px` : topButtonsFit ? 'no search' : 'no search, no buttons'}</output>
      <div role="group" style={{ top: panelsTopPx }} />
    </div>
  )
}

function ToolLayout({ room, row }: { room: number; row: number }) {
  const { topAreaRef, toolRowRef, searchRef, toolsCollapsed } = useMapLayout()
  return (
    <>
      <div
        ref={e => {
          topAreaRef.current = e
          if (e) Object.defineProperty(e, 'clientWidth', { value: room, configurable: true })
        }}
      />
      <div ref={at(searchRef, 0, 320)} />
      <div ref={at(toolRowRef, 0, row)} />
      <output>{toolsCollapsed ? 'folded' : 'full'}</output>
    </>
  )
}

function ReadoutLayout({
  legendLeft,
  height = 400,
  wrapped = false,
}: {
  legendLeft: number
  height?: number
  wrapped?: boolean
}) {
  const layout = useMapLayout({ mouseCoordinatesEnabled: true, hasDifficultyLegend: true })
  const at =
    (ref: { current: HTMLDivElement | null }, left: number, width: number, boxHeight: number) =>
    (element: HTMLDivElement | null) => {
      ref.current = element
      if (element) {
        element.getBoundingClientRect = () =>
          ({ left, width, height: boxHeight, right: left + width, top: 0, bottom: boxHeight }) as DOMRect
      }
    }
  return (
    <div
      ref={at(layout.mapRelativeRef, 0, 1000, height)}
      style={{ '--map-controls-bottom': '60px' } as React.CSSProperties}
    >
      <div ref={at(layout.baseStylesFullRowRef, 16, 300, 28)} />
      {wrapped && <div ref={at(layout.collapsedRowRef, 16, 110, 28)} />}
      <div ref={at(layout.viewModeGroupRef, wrapped ? 100 : 375, 250, wrapped ? 50 : 28)} />
      <div ref={at(layout.difficultyLegendRef, legendLeft, 180, 160)} />
      <div ref={at(layout.mapScaleRef, 0, 100, 26)} />
      <div ref={at(layout.mouseCoordinatesRef, 0, 145, 24)} />
      <output>{layout.showMouseCoordinates ? 'both' : layout.showMapScale ? 'scale only' : 'neither'}</output>
    </div>
  )
}

describe('useMapLayout', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['requestAnimationFrame', 'cancelAnimationFrame'] })
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe = vi.fn()
        disconnect = vi.fn()
      },
    )
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const layout = (places: typeof place) => {
    Object.assign(place, places)
    render(<Layout />)
    act(() => vi.advanceTimersToNextFrame())
    act(() => vi.advanceTimersToNextFrame())
    return screen.getByRole('status').textContent
  }

  it('measures all tools beside the search, even while only the trigger is shown', () => {
    const view = render(<ToolLayout room={900} row={560} />)
    const result = () => {
      act(() => vi.advanceTimersToNextFrame())
      return screen.getByRole('status').textContent
    }
    expect(result()).toBe('full')
    const change = (room: number, row: number) => {
      view.rerender(<ToolLayout room={room} row={row} />)
      fireEvent.resize(window)
      return result()
    }
    expect(change(800, 560)).toBe('folded')
    expect(change(888, 560)).toBe('full')
    expect(change(888, 615)).toBe('folded')
    expect(change(1000, 615)).toBe('full')
  })

  it('turns the view modes into a menu only where they would cover the layer buttons', () => {
    expect(layout({ viewModes: 38, fullRow: 140, collapsedRow: 160 })).toBe('menu')
  })
  it('keeps one row where the collapsed buttons fit', () => {
    expect(layout({ viewModes: 230, fullRow: 400, collapsedRow: 160 })).toBe('in one row')
  })
  it('keeps one row where all buttons fit', () => {
    expect(layout({ viewModes: 540, fullRow: 400, collapsedRow: 160 })).toBe('in one row')
  })

  it('reserves only the row of the layers while the view modes are a menu in it', () => {
    const { container } = render(<ReadoutLayout legendLeft={920} wrapped />)
    act(() => vi.advanceTimersToNextFrame())
    expect((container.firstElementChild as HTMLElement).style.getPropertyValue('--map-picker-height')).toBe('28px')
  })

  it('drops the coordinates before the scale as the room between controls shrinks', () => {
    const view = render(<ReadoutLayout legendLeft={920} />)
    const result = () => {
      act(() => vi.advanceTimersToNextFrame())
      return screen.getByRole('status').textContent
    }
    const changeRoom = (legendLeft: number, height?: number) => {
      view.rerender(<ReadoutLayout legendLeft={legendLeft} height={height} />)
      fireEvent.resize(window)
      return result()
    }
    expect(result()).toBe('both')
    expect(changeRoom(820)).toBe('scale only')
    expect(changeRoom(730)).toBe('neither')
    expect(changeRoom(920, 100)).toBe('neither')
    expect(changeRoom(920)).toBe('both')
  })

  it.each([
    [
      'keeps the search beside the buttons where both fit',
      { left: 0, top: 56, width: 1400, height: 800 },
      { left: 940, top: 68, width: 444, height: 30 },
      { left: 556, top: 68, width: 320, height: 38 },
      '12 px',
      48,
    ],
    [
      'puts the search below all rows of the buttons',
      { left: 20, top: 56, width: 350, height: 780 },
      { left: 87, top: 68, width: 267, height: 66 },
      { left: 84, top: 68, width: 270, height: 38 },
      '84 px',
      84,
    ],
    [
      'hides only the search on a narrow map between two panels',
      { left: 288, top: 56, width: 224, height: 900 },
      { left: 360, top: 68, width: 136, height: 174 },
      { left: 352, top: 68, width: 144, height: 38 },
      'no search',
      192,
    ],
    [
      'hides search and buttons on the strip beside an open panel',
      { left: 288, top: 56, width: 82, height: 780 },
      { left: 288, top: 68, width: 66, height: 190 },
      { left: 352, top: 68, width: 2, height: 38 },
      'no search, no buttons',
      208,
    ],
  ])('%s', (_, map, buttons, search, expected, panelsTop) => {
    render(<SearchLayout map={map} buttons={buttons} search={search} />)
    act(() => vi.advanceTimersToNextFrame())
    expect(screen.getByRole('status').textContent).toBe(expected)
    // The panels of the buttons never cover them.
    expect(screen.getByRole('group').style.top).toBe(`${panelsTop}px`)
  })
})
