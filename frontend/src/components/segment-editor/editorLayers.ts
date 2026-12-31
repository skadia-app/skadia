import type {
  CircleLayerSpecification,
  DataDrivenPropertyValueSpecification,
  LineLayerSpecification,
  SymbolLayerSpecification,
} from 'maplibre-gl'
import { EDIT_CASING_COLOR, EDIT_COLOR, EDIT_LABEL_COLOR, EDIT_POINT_COLOR } from './editorColors'

/**
 * The line being edited or selected, from bottom to top: a border, so that it
 * stands out on any map, and the line itself with `id`.
 */
export function editLineLayers(
  id: string,
  source: string,
  color: DataDrivenPropertyValueSpecification<string> = EDIT_COLOR,
  opacity = 1,
): LineLayerSpecification[] {
  const line = {
    type: 'line',
    source,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
  } as const
  return [
    {
      ...line,
      id: `${id}-casing`,
      paint: { 'line-color': EDIT_CASING_COLOR, 'line-width': 8, 'line-opacity': 0.95 * opacity },
    },
    { ...line, id, paint: { 'line-color': color, 'line-width': 4, 'line-opacity': opacity } },
  ]
}

/** Placed points with their `label` in a circle. */
export function editPointLayers(
  id: string,
  labelId: string,
  source: string,
): [CircleLayerSpecification, SymbolLayerSpecification] {
  return [
    {
      id,
      type: 'circle',
      source,
      paint: {
        'circle-radius': 13,
        'circle-color': EDIT_POINT_COLOR,
        'circle-stroke-width': 2,
        'circle-stroke-color': EDIT_COLOR,
      },
    },
    {
      id: labelId,
      type: 'symbol',
      source,
      layout: { 'text-field': ['get', 'label'], 'text-font': ['Noto Sans Regular'], 'text-size': 11 },
      paint: { 'text-color': EDIT_LABEL_COLOR },
    },
  ]
}
