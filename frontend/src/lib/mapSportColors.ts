import type { ExpressionSpecification } from 'maplibre-gl'
import { isHexColor } from '@/lib/cssColor'
import { resolveSportColor, type SportColors } from '@/lib/sportColors'
import { SPORT_KEY_SEPARATOR } from '@/lib/sportOptions'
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

  // Subtypes without a color of their own inherit their sport, including ones new to this client.
  const bySport = matchSportColors(
    'sport_type',
    SPORT_DEFS.map(({ sportType }) => [sportType, resolveSportColor(globalColors, { sport_type: sportType })]),
    config.uniformColor,
  )
  const [first, ...rest] = Object.entries(globalColors).filter(
    ([key, color]) => !key.startsWith('category:') && key.includes(SPORT_KEY_SEPARATOR) && isHexColor(color),
  )
  if (!first) return bySport
  const tupleKey: ExpressionSpecification = ['concat', ['get', 'sport_type'], SPORT_KEY_SEPARATOR, ['get', 'sub_type']]
  return ['match', tupleKey, first[0], first[1], ...rest.flat(), bySport]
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
