import { createRef } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { useUser } from '@/providers/UserProvider'
import { MapBottomReadout } from './MapBottomReadout'

vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: vi.fn() }))
vi.mock('@/lib/maplibre', () => ({
  ScaleControl: class {
    private element = document.createElement('div')
    constructor({ unit }: { unit: string }) {
      this.element.textContent = unit === 'imperial' ? '100 ft' : '100 m'
    }
    onAdd() {
      return this.element
    }
    onRemove() {
      this.element.remove()
    }
  },
}))

function setup() {
  const canvas = document.createElement('canvas')
  document.body.appendChild(canvas)
  canvas.getBoundingClientRect = () => ({ left: 10, top: 20, width: 300, height: 200 }) as DOMRect
  const map = {
    getCanvas: () => canvas,
    unproject: vi.fn(() => ({ lat: 12.3456781, lng: 314.321099 })),
    on: vi.fn(),
    off: vi.fn(),
  }
  const props = {
    map: map as unknown as MapLibreMap,
    menuOpen: false,
    mouseCoordinatesEnabled: true,
    mapScaleRef: createRef<HTMLDivElement>(),
    mouseCoordinatesRef: createRef<HTMLDivElement>(),
    readoutLeftPx: 16,
    showMapScale: true,
    showMouseCoordinates: true,
  }
  vi.mocked(useUser).mockReturnValue({ units: 'metric' } as ReturnType<typeof useUser>)
  const view = render(<MapBottomReadout {...props} />)
  const pointer = (type: string, pointerType: string, target: Window | HTMLElement = canvas) => {
    const event = new MouseEvent(type, { clientX: 40, clientY: 60 })
    Object.defineProperty(event, 'pointerType', { value: pointerType })
    fireEvent(target, event)
  }
  return { view, props, canvas, map, pointer }
}

describe('MapBottomReadout', () => {
  it('clears the last position on leave, touch or menu open', () => {
    const { view, props, canvas, map, pointer } = setup()
    const position = '12.345678, -45.678901'
    try {
      expect(screen.queryByText(position)).toBeNull()
      pointer('pointermove', 'mouse')
      expect(map.unproject).toHaveBeenLastCalledWith([30, 40])
      expect(screen.queryByText(position)).not.toBeNull()
      pointer('pointerleave', 'mouse')
      expect(screen.queryByText(position)).toBeNull()
      pointer('pointermove', 'mouse')
      pointer('pointerdown', 'touch', window)
      expect(screen.queryByText(position)).toBeNull()
      pointer('pointermove', 'touch')
      expect(screen.queryByText(position)).toBeNull()
      pointer('pointermove', 'mouse')
      view.rerender(<MapBottomReadout {...props} menuOpen />)
      pointer('pointermove', 'mouse')
      expect(screen.queryByText(position)).toBeNull()
      view.rerender(<MapBottomReadout {...props} />)
      expect(screen.queryByText(position)).toBeNull()
      pointer('pointermove', 'mouse')
      expect(screen.queryByText(position)).not.toBeNull()
    } finally {
      canvas.remove()
    }
  })

  it('uses the account’s current system of units', () => {
    const { view, props, canvas } = setup()
    try {
      expect(screen.queryByText('100 m')).not.toBeNull()
      vi.mocked(useUser).mockReturnValue({ units: 'imperial' } as ReturnType<typeof useUser>)
      view.rerender(<MapBottomReadout {...props} />)
      expect(screen.queryByText('100 m')).toBeNull()
      expect(screen.queryByText('100 ft')).not.toBeNull()
    } finally {
      canvas.remove()
    }
  })
})
