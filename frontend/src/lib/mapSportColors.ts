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
  const [first, ...others] = SPORT_DEFS
  const entries = others.flatMap(({ sportType }) => [sportType, resolveSportColor(globalColors, sportType)])
  return [
    'match',
    ['get', 'sport_type'],
    first.sportType,
    resolveSportColor(globalColors, first.sportType),
    ...entries,
    config.uniformColor,
  ]
}
