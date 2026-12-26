import type { ExpressionSpecification } from 'maplibre-gl'
import { resolveSportColor, type SportColors } from '@/lib/sportColors'
import { SPORT_DEFS } from '@/lib/sportTaxonomy'

export interface MapSportColorConfig {
  mode: 'uniform' | 'per-type'
  uniformColor: string
}

export function buildMapLineColor(
  config: MapSportColorConfig,
  globalColors: SportColors,
): string | ExpressionSpecification {
  if (config.mode === 'uniform') return config.uniformColor

  // All subtypes inherit their base sport, including ones new to this client.
  return matchSportColors(
    'sport_type',
    SPORT_DEFS.map(({ sportType }) => [sportType, resolveSportColor(globalColors, sportType)]),
    config.uniformColor,
  )
}

export function matchSportColors(
  property: 'sport_type' | 'sport_group',
  entries: [string, string][],
  fallback: string,
): string | ExpressionSpecification {
  const [first, ...rest] = entries
  if (!first) return fallback
  return ['match', ['get', property], first[0], first[1], ...rest.flat(), fallback]
}
