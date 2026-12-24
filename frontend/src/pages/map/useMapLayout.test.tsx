import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useMapLayout } from './useMapLayout'

// Left edge of the view modes and right edges of both rows with layer buttons.
const place = { viewModes: 0, fullRow: 0, collapsedRow: 0 }
const box = (left: number, right: number) => (element: HTMLElement | null) => {
  if (element) element.getBoundingClientRect = () => ({ left, right, width: right - left }) as DOMRect
}

function Layout() {
  const { baseStylesFullRowRef, collapsedRowRef, viewModeGroupRef, baseStylesCollapsed, viewModesRaised } =
    useMapLayout()
  const at = (ref: { current: HTMLDivElement | null }, left: number, right: number) => (e: HTMLDivElement | null) => {
    box(left, right)(e)
    ref.current = e
  }
  return (
    <>
      <div ref={at(baseStylesFullRowRef, 16, place.fullRow)} />
      {baseStylesCollapsed && <div ref={at(collapsedRowRef, 16, place.collapsedRow)} />}
      <div ref={at(viewModeGroupRef, place.viewModes, place.viewModes + 220)} />
      <output>{viewModesRaised ? 'raised' : 'in one row'}</output>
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

  it('raises the view modes only where they would cover the layer buttons', () => {
    expect(layout({ viewModes: 38, fullRow: 140, collapsedRow: 160 })).toBe('raised')
  })
  it('keeps one row where the collapsed buttons fit', () => {
    expect(layout({ viewModes: 230, fullRow: 400, collapsedRow: 160 })).toBe('in one row')
  })
  it('keeps one row where all buttons fit', () => {
    expect(layout({ viewModes: 540, fullRow: 400, collapsedRow: 160 })).toBe('in one row')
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
