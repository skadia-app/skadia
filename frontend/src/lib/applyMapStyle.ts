import type { Map as MapLibreMap, StyleSpecification } from '@/lib/maplibre'

/** Replace a resolved style when its key differs from the currently applied key. */
export function applyMapStyle(
  map: Pick<MapLibreMap, 'setStyle'> | null,
  style: StyleSpecification | string | null,
  styleKey: string | null,
  appliedKey: { current: string | null },
  beforeReplace?: () => void,
) {
  if (!map || !style || !styleKey || appliedKey.current === styleKey) return
  // Record before callbacks: cancelling an interaction must not reapply the same key.
  appliedKey.current = styleKey
  beforeReplace?.()
  map.setStyle(style)
}
