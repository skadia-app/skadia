import * as maplibregl from '@/lib/maplibre'
import type { SummitKind } from './summitConstants'

export interface SummitMarker {
  marker: maplibregl.Marker
  abort: () => void
}

const SUMMIT_PATH = '<path d="M3 20l6.5-11L13 15l4-6 4 11H3z"/>'
// Passes and saddles: diamond with a dip, matching the pass icon of the map overlay.
const PASS_PATH = '<path d="M12 3l9 9-9 9-9-9 9-9z"/><path d="M7.5 10.5Q12 15.5 16.5 10.5" fill="none"/>'

export function createSummitMarker(
  isSelected: boolean,
  onClick: () => void,
  kind: SummitKind = 'summit',
): SummitMarker {
  const el = document.createElement('div')
  el.className = 'summit-marker'
  el.dataset.kind = kind
  el.style.cssText = 'width:28px;height:28px;cursor:pointer;display:flex;align-items:center;justify-content:center;'
  const path = kind === 'summit' ? SUMMIT_PATH : PASS_PATH
  el.innerHTML = isSelected
    ? `<svg width="28" height="28" viewBox="0 0 24 24" fill="#f97316" stroke="white" stroke-width="2">${path}</svg>`
    : `<svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="#c2410c" stroke-width="2.5">${path}</svg>`

  const controller = new AbortController()
  el.addEventListener('click', onClick, { signal: controller.signal })

  const marker = new maplibregl.Marker({ element: el })
  return { marker, abort: () => controller.abort() }
}
