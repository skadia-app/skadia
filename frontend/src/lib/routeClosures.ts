// How the map marks the closures on the planned route.
import type * as maplibregl from 'maplibre-gl'
import { RED } from '@/lib/trailClosures'

export const ROUTE_CLOSURES = 'route-closures'

/** In drawing order. */
export const ROUTE_CLOSURE_LAYERS = [
  'route-closures-casing',
  'route-closures-soon',
  'route-closures-lines',
  'route-closures-symbols',
] as const

/** The features have the property `soon` and a point for the symbol of each line. */
export function closureMarkLayers(): maplibregl.LayerSpecification[] {
  const [casing, soon, lines, symbols] = ROUTE_CLOSURE_LAYERS
  const isLine: maplibregl.ExpressionSpecification = ['==', ['geometry-type'], 'LineString']
  const isSoon: maplibregl.ExpressionSpecification = ['get', 'soon']
  return [
    {
      id: casing,
      type: 'line',
      source: ROUTE_CLOSURES,
      filter: isLine,
      layout: { 'line-cap': 'round', 'line-join': 'round' },
      paint: { 'line-color': '#ffffff', 'line-width': 10, 'line-opacity': ['case', isSoon, 0.75, 0.95] },
    },
    {
      id: soon,
      type: 'line',
      source: ROUTE_CLOSURES,
      filter: ['all', isLine, isSoon],
      layout: { 'line-join': 'round' },
      paint: { 'line-color': RED, 'line-width': 5, 'line-opacity': 0.65, 'line-dasharray': [2, 1.2] },
    },
    {
      id: lines,
      type: 'line',
      source: ROUTE_CLOSURES,
      filter: ['all', isLine, ['!', isSoon]],
      layout: { 'line-cap': 'round', 'line-join': 'round' },
      paint: { 'line-color': RED, 'line-width': 6 },
    },
    {
      id: symbols,
      type: 'symbol',
      source: ROUTE_CLOSURES,
      filter: ['==', ['geometry-type'], 'Point'],
      layout: {
        'icon-image': ['case', isSoon, 'notice-closure-soon', 'notice-closure'],
        'icon-allow-overlap': true,
        'icon-ignore-placement': true,
        // Those that apply already are drawn last.
        'symbol-sort-key': ['case', isSoon, 0, 1],
      },
    },
  ]
}
