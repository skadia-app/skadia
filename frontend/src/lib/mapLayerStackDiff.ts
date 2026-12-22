import type { MapLayer } from '@/api/mapLayers'
import { mapLayerId, renderFingerprint } from '@/lib/mapLayerSource'

export interface StackDiffOp {
  op: 'add' | 'remove' | 'replace' | 'paint-update'
  layer: MapLayer
}

function needsRecreate(old: MapLayer, layer: MapLayer): boolean {
  return (
    renderFingerprint(old) !== renderFingerprint(layer) ||
    old.enabled !== layer.enabled ||
    old.sort_order !== layer.sort_order
  )
}

/**
 * Compute the minimal set of MapLibre source/layer mutations needed to bring
 * an existing stack from `prev` to `next`.
 *
 * Identity is the id on the map. Source, enabled and sort_order changes force a
 * 'replace' (full source+layer recreate). A pure default_opacity change emits
 * 'paint-update' instead so the caller can call setPaintProperty without
 * re-fetching tiles — this matters for the user-overlay opacity slider where
 * each step would otherwise tear down and re-add the raster source.
 * Pure metadata fields (id, created_at, is_system, etc.) don't trigger any op.
 */
export function mapLayerStackDiff(prev: MapLayer[], next: MapLayer[]): StackDiffOp[] {
  const ops: StackDiffOp[] = []
  const prevById = new Map(prev.map(l => [mapLayerId(l), l]))
  const nextById = new Map(next.map(l => [mapLayerId(l), l]))

  for (const [id, layer] of nextById) {
    const old = prevById.get(id)
    if (!old) {
      ops.push({ op: 'add', layer })
      continue
    }
    if (needsRecreate(old, layer)) {
      ops.push({ op: 'replace', layer })
      continue
    }
    if (old.default_opacity !== layer.default_opacity) {
      ops.push({ op: 'paint-update', layer })
    }
  }

  for (const [id, layer] of prevById) {
    if (!nextById.has(id)) ops.push({ op: 'remove', layer })
  }

  return ops
}
