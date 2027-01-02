// frontend/src/hooks/useLayerOrder.ts
import { useCallback, useState } from 'react'
import type * as maplibregl from 'maplibre-gl'
import { AVALANCHE_REPORTS } from '@/lib/avalancheReports'
import { COVERAGE_GROUPS } from '@/lib/coverageLayers'
import { layersOfOverlay } from '@/lib/mapOverlay'
import { CLOSURE_SYMBOL_LAYERS, TRAIL_CLOSURES } from '@/lib/trailClosures'
import { isUserLayerEntryKey } from '@/lib/userMapLayer'

export interface LayerEntry {
  key: string
  zone: 'above' | 'below'
  /** Ids of map layers or of overlays, whose layers all move together. */
  maplibreIds: string[]
}

/** The layers of an entry that are on the map, in drawing order. */
const layersOfEntry = (map: maplibregl.Map, { maplibreIds }: LayerEntry): string[] =>
  maplibreIds.flatMap(id => layersOfOverlay(map, id))

const LS_KEY = 'skadia-layer-order'

const CLOSURES: LayerEntry = {
  key: 'trailClosures',
  zone: 'above',
  maplibreIds: [TRAIL_CLOSURES, ...CLOSURE_SYMBOL_LAYERS],
}

const AVALANCHES: LayerEntry = { key: 'avalancheReports', zone: 'below', maplibreIds: [AVALANCHE_REPORTS] }

/** These start as the first of their zone, also in an order saved before they existed. */
const FIRST_OF_ZONE: LayerEntry[] = [CLOSURES, AVALANCHES]

const SYSTEM_DEFAULTS: LayerEntry[] = [
  ...FIRST_OF_ZONE,
  // Visited summits last so they stay above the unvisited markers.
  { key: 'summits', zone: 'above', maplibreIds: ['summits-layer', 'summits-visited-layer'] },
  { key: 'waters', zone: 'above', maplibreIds: ['waters-layer'] },
  { key: 'forests', zone: 'above', maplibreIds: ['forests-layer'] },
  { key: 'visitedPois', zone: 'above', maplibreIds: ['visited-pois-layer'] },
  { key: 'amenities', zone: 'above', maplibreIds: ['pois-layer'] },
  ...COVERAGE_GROUPS.map(({ entryKey }): LayerEntry => ({ key: entryKey, zone: 'below', maplibreIds: [] })),
]

// Fix 2: validate saved items and merge missing SYSTEM_DEFAULTS keys;
// prune stale keys (renamed system keys, deleted user layers not cleaned up via removeUserEntry)
function mergeWithDefaults(saved: LayerEntry[]): LayerEntry[] {
  const systemKeys = new Set(SYSTEM_DEFAULTS.map(d => d.key))
  const valid = saved.filter(
    e =>
      typeof e.key === 'string' &&
      Array.isArray(e.maplibreIds) &&
      (e.zone === 'above' || e.zone === 'below') &&
      (systemKeys.has(e.key) || isUserLayerEntryKey(e.key)),
  )
  const savedKeys = new Set(valid.map(e => e.key))
  const missing = SYSTEM_DEFAULTS.filter(d => !savedKeys.has(d.key))
  return [
    ...missing.filter(d => FIRST_OF_ZONE.includes(d)),
    ...valid,
    ...missing.filter(d => !FIRST_OF_ZONE.includes(d)),
  ]
}

function loadFromStorage(): LayerEntry[] | null {
  try {
    const raw = localStorage.getItem(LS_KEY)
    return raw ? mergeWithDefaults(JSON.parse(raw) as LayerEntry[]) : null
  } catch {
    return null
  }
}

function persist(entries: LayerEntry[]) {
  localStorage.setItem(LS_KEY, JSON.stringify(entries))
}

export function useLayerOrder() {
  const [entries, setEntries] = useState<LayerEntry[]>(() => loadFromStorage() ?? SYSTEM_DEFAULTS)

  // Fix 3: registerIds now calls persist
  const registerIds = useCallback((key: string, ids: string[]) => {
    setEntries(prev => {
      const next = prev.map(e => (e.key === key ? { ...e, maplibreIds: ids } : e))
      persist(next)
      return next
    })
  }, [])

  // Add a user layer entry if not present. A stored one keeps its place, but an
  // older version may have saved other MapLibre ids with it.
  const addUserEntry = useCallback((key: string, zone: 'above' | 'below', maplibreIds: string[]) => {
    setEntries(prev => {
      const stored = prev.find(e => e.key === key)
      if (stored && stored.maplibreIds.join() === maplibreIds.join()) return prev
      const next = stored
        ? prev.map(e => (e === stored ? { ...e, maplibreIds } : e))
        : [...prev, { key, zone, maplibreIds }]
      persist(next)
      return next
    })
  }, [])

  // Remove a user layer entry
  const removeUserEntry = useCallback((key: string) => {
    setEntries(prev => {
      const next = prev.filter(e => e.key !== key)
      persist(next)
      return next
    })
  }, [])

  // Reorder to drop position. The dragged item inherits the target's zone (cross-zone drops allowed).
  // toKey === null places at the end of the given fallbackZone.
  const moveTo = useCallback((key: string, toKey: string | null, fallbackZone?: 'above' | 'below') => {
    setEntries(prev => {
      const fromIdx = prev.findIndex(e => e.key === key)
      if (fromIdx < 0) return prev
      const next = [...prev]
      const [item] = next.splice(fromIdx, 1)
      if (toKey === null) {
        const zone = fallbackZone ?? item.zone
        let insertIdx = next.length
        for (let i = next.length - 1; i >= 0; i--) {
          if (next[i].zone === zone) {
            insertIdx = i + 1
            break
          }
          if (i === 0) insertIdx = 0
        }
        next.splice(insertIdx, 0, { ...item, zone })
      } else {
        const toIdx = next.findIndex(e => e.key === toKey)
        if (toIdx < 0) return prev
        next.splice(toIdx, 0, { ...item, zone: next[toIdx].zone })
      }
      persist(next)
      return next
    })
  }, [])

  // Zone-aware: below-zone entries are placed before the layer that `findAnchor`
  // returns, above-zone entries pushed to the top of the stack. Without an anchor
  // there is nothing the below-zone entries could cover, and they are only put in
  // order. One of them cannot be the anchor, or the others would sink below it.
  const applyOrder = useCallback(
    (map: maplibregl.Map, findAnchor?: (belowIds: ReadonlySet<string>) => string | undefined) => {
      const aboveEntries = [...entries].filter(e => e.zone === 'above').reverse()

      const belowEntries = [...entries].filter(e => e.zone === 'below').reverse()
      const belowIds = new Set(belowEntries.flatMap(entry => layersOfEntry(map, entry)))
      const anchor = findAnchor?.(belowIds)
      for (const id of belowIds) {
        try {
          map.moveLayer(id, anchor)
        } catch {
          /* best-effort */
        }
      }

      for (const entry of aboveEntries) {
        for (const id of layersOfEntry(map, entry)) {
          try {
            map.moveLayer(id)
          } catch {
            /* best-effort */
          }
        }
      }
    },
    [entries],
  )

  return {
    layerEntries: entries,
    registerIds,
    addUserEntry,
    removeUserEntry,
    moveTo,
    applyOrder,
  }
}
