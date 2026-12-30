import { act, render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MultiTrackMap from './MultiTrackMap'
import { SourcesProvider, type SourceInfo } from './SourcesContext'

const map = vi.hoisted(() => ({
  sources: new Set<string>(),
  /** Layer IDs from bottom to top with their paint. */
  layers: [] as { id: string; paint: Record<string, unknown> }[],
}))

vi.mock('@/lib/maplibre', () => ({
  Map: class {
    style = { _loaded: true }
    on() {}
    addControl() {}
    remove() {}
    // Tiles are still loading.
    loaded = () => false
    fitBounds() {}
    addSource(id: string) {
      map.sources.add(id)
    }
    getSource(id: string) {
      return map.sources.has(id) ? { setData: () => {} } : undefined
    }
    removeSource(id: string) {
      map.sources.delete(id)
    }
    addLayer(layer: { id: string; paint: Record<string, unknown> }) {
      map.layers.push({ id: layer.id, paint: { ...layer.paint } })
    }
    getLayer(id: string) {
      return map.layers.find(layer => layer.id === id)
    }
    removeLayer(id: string) {
      map.layers = map.layers.filter(layer => layer.id !== id)
    }
    moveLayer(id: string) {
      const layer = this.getLayer(id)!
      this.removeLayer(id)
      map.layers.push(layer)
    }
    setPaintProperty(id: string, name: string, value: unknown) {
      this.getLayer(id)!.paint[name] = value
    }
  },
  NavigationControl: class {},
  LngLatBounds: class {
    extend() {}
  },
  Marker: class {},
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ baseLayers: [], style: 'style', styleKey: 'style', selectedKey: 'style' }),
}))

const source = (id: string, color: string): SourceInfo => ({
  id,
  label: id,
  color,
  streams: [
    { time: '2026-05-18T08:00:00Z', lat: 1, lng: 1 },
    { time: '2026-05-18T08:00:10Z', lat: 2, lng: 2 },
  ] as SourceInfo['streams'],
})

const tree = (sources: SourceInfo[]) => (
  <SourcesProvider sources={sources}>
    <MultiTrackMap showStyleSwitcher={false} />
  </SourcesProvider>
)

beforeEach(() => {
  map.sources.clear()
  map.layers = []
})

describe('the tracks on the map', () => {
  it('follow the sources: gone ones are removed, the others take their new color and place', async () => {
    const page = render(tree([source('a', '#111111'), source('b', '#222222'), source('c', '#333333')]))
    expect(map.layers.map(l => l.id)).toEqual(['track-line-c', 'track-line-b', 'track-line-a'])

    await act(async () => page.rerender(tree([source('c', '#111111'), source('a', '#222222')])))

    expect([...map.sources].sort()).toEqual(['track-a', 'track-c'])
    expect(map.layers.map(l => l.id)).toEqual(['track-line-a', 'track-line-c'])
    const [second, first] = map.layers
    expect(first!.paint).toMatchObject({ 'line-color': '#111111', 'line-width': 4 })
    expect(first!.paint['line-dasharray']).toBeUndefined()
    expect(second!.paint).toMatchObject({ 'line-color': '#222222', 'line-width': 3, 'line-dasharray': [4, 2] })
  })
})
