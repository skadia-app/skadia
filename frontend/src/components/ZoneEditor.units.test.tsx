import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ZoneEditor from './ZoneEditor'
import * as maplibregl from '@/lib/maplibre'

const mockStyle = vi.hoisted(() => ({ key: 'osm' }))

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'en',
  units: 'imperial',
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    style: { version: 8, sources: {}, layers: [] },
    styleKey: mockStyle.key,
    layerKey: 'osm',
    layer: null,
    isLoading: false,
    isFallbackActive: false,
    baseLayers: [],
    overlays: [],
    disabled: [],
  }),
}))

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, params?: Record<string, unknown>) => {
      const labels: Record<string, string> = {
        'zoneEditor.circle': 'Circle',
        'zoneEditor.polygon': 'Polygon',
        'zoneEditor.circleHint': 'Click the map to set the center.',
        'zoneEditor.radius': 'Radius',
      }
      if (key === 'zoneEditor.pinCoordinates') return `Pin: ${params?.lat}, ${params?.lng}`
      return labels[key] ?? key
    },
  }),
}))

vi.mock('maplibre-gl', () => {
  const api = {
    Map: vi.fn(function () {
      const canvas = document.createElement('canvas')
      return {
        addControl: vi.fn(),
        addLayer: vi.fn(),
        addSource: vi.fn(),
        fitBounds: vi.fn(),
        getCanvas: () => canvas,
        getLayer: vi.fn(),
        getSource: vi.fn(),
        isStyleLoaded: () => false,
        on: vi.fn(),
        once: vi.fn(),
        project: vi.fn(),
        remove: vi.fn(),
        setLayoutProperty: vi.fn(),
        setStyle: vi.fn(),
      }
    }),
    Marker: vi.fn(function () {
      return {
        addTo: vi.fn().mockReturnThis(),
        getLngLat: () => ({ lng: 10, lat: 50 }),
        on: vi.fn().mockReturnThis(),
        remove: vi.fn(),
        setLngLat: vi.fn().mockReturnThis(),
      }
    }),
    NavigationControl: vi.fn(function () {}),
    LngLatBounds: vi.fn(function () {
      return {
        extend: vi.fn(),
      }
    }),
  }
  return { ...api, default: api }
})

describe('ZoneEditor unit preferences', () => {
  it('formats circle radius controls with the selected user unit', () => {
    mockUserPrefs.units = 'imperial'

    render(
      <ZoneEditor
        value={{ mode: 'circle', center: [10, 50], radiusM: 1609.344 }}
        onChange={vi.fn()}
        minRadiusM={100}
        maxRadiusM={1609.344}
      />,
    )

    expect(screen.getByText('Radius')).toBeInTheDocument()
    expect(screen.getByRole('spinbutton')).toHaveValue(5280)
    expect(screen.getByText('ft')).toBeInTheDocument()
    expect(screen.getByText('(1.0 mi)')).toBeInTheDocument()
    expect(screen.getByText('328 ft')).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.queryByText('m')).not.toBeInTheDocument()
  })
})

describe('ZoneEditor map styles', () => {
  beforeEach(() => {
    mockStyle.key = 'osm'
    vi.mocked(maplibregl.Map).mockClear()
  })

  it('updates only changed resolved keys without recreating the map or emitting geometry', () => {
    const onChange = vi.fn()
    const value = { mode: 'circle' as const, center: [20, 10] as [number, number], radiusM: 300 }
    const view = render(<ZoneEditor value={value} onChange={onChange} />)
    const map = vi.mocked(maplibregl.Map).mock.results[0].value as maplibregl.Map
    onChange.mockClear()
    view.rerender(<ZoneEditor value={value} onChange={onChange} />)
    expect(map.setStyle).not.toHaveBeenCalled()
    mockStyle.key = 'osm:dark'
    view.rerender(<ZoneEditor value={value} onChange={onChange} />)
    expect(map.setStyle).toHaveBeenCalledOnce()
    expect(maplibregl.Map).toHaveBeenCalledOnce()
    expect(onChange).not.toHaveBeenCalled()
    view.unmount()
    expect(map.remove).toHaveBeenCalledOnce()
    render(<ZoneEditor value={value} onChange={onChange} />)
    expect(maplibregl.Map).toHaveBeenCalledTimes(2)
    const reopened = vi.mocked(maplibregl.Map).mock.results[1].value as maplibregl.Map
    expect(reopened.setStyle).not.toHaveBeenCalled()
  })

  it('keeps hole drawing, grabbing and disposal cursor policy local to the zone editor', () => {
    const onChange = vi.fn()
    const view = render(
      <ZoneEditor
        value={{
          mode: 'polygon',
          polygon: {
            type: 'Polygon',
            coordinates: [
              [
                [20, 10],
                [22, 10],
                [22, 12],
                [20, 10],
              ],
            ],
          },
        }}
        onChange={onChange}
        enableHoles
      />,
    )
    const map = vi.mocked(maplibregl.Map).mock.results[0].value as maplibregl.Map
    const container = vi.mocked(maplibregl.Map).mock.calls[0][0].container as HTMLElement
    const canvas = map.getCanvas()
    onChange.mockClear()
    fireEvent.mouseMove(canvas)
    expect(container).not.toHaveClass('ze-cursor-crosshair')
    fireEvent.click(screen.getByRole('button', { name: 'zoneEditor.addHole' }))
    expect(container).toHaveClass('ze-cursor-crosshair')
    fireEvent.mouseDown(canvas)
    fireEvent.mouseMove(canvas)
    expect(container).toHaveClass('ze-cursor-grabbing')
    expect(container).not.toHaveClass('ze-cursor-crosshair')
    fireEvent.mouseUp(canvas)
    expect(container).toHaveClass('ze-cursor-crosshair')
    fireEvent.click(screen.getByRole('button', { name: 'common.cancel' }))
    fireEvent.mouseMove(canvas)
    expect(container).not.toHaveClass('ze-cursor-crosshair')
    expect(container).not.toHaveClass('ze-cursor-grabbing')
    expect(onChange).not.toHaveBeenCalled()
    view.unmount()
    fireEvent.mouseDown(canvas)
    expect(container).not.toHaveClass('ze-cursor-grabbing')
    expect(map.remove).toHaveBeenCalledOnce()
  })

  it('keeps an explicit mapStyle independent from resolved style changes', () => {
    const onChange = vi.fn()
    const value = { mode: 'circle' as const, center: [20, 10] as [number, number], radiusM: 300 }
    const view = render(<ZoneEditor value={value} onChange={onChange} mapStyle="/example-style.json" />)
    const map = vi.mocked(maplibregl.Map).mock.results[0].value as maplibregl.Map
    onChange.mockClear()
    mockStyle.key = 'osm:dark'
    view.rerender(<ZoneEditor value={value} onChange={onChange} mapStyle="/example-style.json" />)
    expect(map.setStyle).not.toHaveBeenCalled()
    // The existing explicit-style key stays fixed even for another override URL.
    view.rerender(<ZoneEditor value={value} onChange={onChange} mapStyle="/other-example-style.json" />)
    expect(map.setStyle).not.toHaveBeenCalled()
    view.rerender(<ZoneEditor value={value} onChange={onChange} />)
    expect(map.setStyle).toHaveBeenCalledOnce()
    expect(maplibregl.Map).toHaveBeenCalledOnce()
    expect(onChange).not.toHaveBeenCalled()
  })
})
