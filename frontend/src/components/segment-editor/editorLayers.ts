import type { LineLayerSpecification } from 'maplibre-gl'
import { EDIT_CASING_COLOR, EDIT_COLOR } from './editorColors'

/**
 * The line being edited or selected, from bottom to top: a white border, so that
 * it stands out on any map, and the line itself with `id`.
 */
export function editLineLayers(id: string, source: string): LineLayerSpecification[] {
  const line = {
    type: 'line',
    source,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
  } as const
  return [
    { ...line, id: `${id}-casing`, paint: { 'line-color': EDIT_CASING_COLOR, 'line-width': 8, 'line-opacity': 0.95 } },
    { ...line, id, paint: { 'line-color': EDIT_COLOR, 'line-width': 4 } },
  ]
}
