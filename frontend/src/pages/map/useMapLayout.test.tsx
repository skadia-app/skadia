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
})
