import * as maplibregl from '@/lib/maplibre'
import { SUMMIT_MARKER_FILL, SUMMIT_MARKER_SELECTED_FILL, summitMarkerSvg } from '@/lib/summitMarkers'
import type { SummitKind } from './summitConstants'

export interface SummitMarker {
  marker: maplibregl.Marker
  abort: () => void
}

/**
 * DOM marker of the summit collection map. Same shapes as the map symbol
 * layers (summits: triangle with snow cap; passes and saddles: diamond with a
 * dip); the selected entry is highlighted with an orange fill and drawn larger.
 */
export function createSummitMarker(
  isSelected: boolean,
  onClick: () => void,
  kind: SummitKind = 'summit',
): SummitMarker {
  const el = document.createElement('div')
  el.className = 'summit-marker'
  el.dataset.kind = kind
  el.style.cssText = 'width:28px;height:28px;cursor:pointer;display:flex;align-items:center;justify-content:center;'
  el.innerHTML = summitMarkerSvg(kind === 'summit' ? 'summit' : 'pass', {
    fill: isSelected ? SUMMIT_MARKER_SELECTED_FILL : SUMMIT_MARKER_FILL,
    size: isSelected ? 28 : 24,
  })

  const controller = new AbortController()
  el.addEventListener('click', onClick, { signal: controller.signal })

  const marker = new maplibregl.Marker({ element: el })
  return { marker, abort: () => controller.abort() }
}
