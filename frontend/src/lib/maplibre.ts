import * as maplibregl from 'maplibre-gl'
import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url'
import { retryTiles } from '@/lib/tileRetry'

// MapLibre GL JS v6 loads its Web Worker externally instead of using an inlined
// Blob worker. Register Vite's emitted worker asset URL once before any Map is
// constructed; check presence via `in` before property access so partial Vitest
// module mocks of 'maplibre-gl' (whose Proxy throws on missing exports) do not fail.
if ('setWorkerUrl' in maplibregl && typeof maplibregl.setWorkerUrl === 'function' && workerUrl) {
  maplibregl.setWorkerUrl(workerUrl)
}

function withTileRetry(Base: typeof maplibregl.Map): typeof maplibregl.Map {
  return class extends Base {
    constructor(options: maplibregl.MapOptions) {
      super(options)
      retryTiles(this)
    }
  }
}

export * from 'maplibre-gl'

// Takes the place of the Map exported above, so every map of the app has it.
const SkadiaMap = 'Map' in maplibregl ? withTileRetry(maplibregl.Map) : (undefined as never)
type SkadiaMap = maplibregl.Map
export { SkadiaMap as Map }
