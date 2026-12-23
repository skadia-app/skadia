/** Key of a group in the state that is stored in the browser. */
export type CoverageGroupKey = 'nature' | 'noise' | 'trafficUrban'

interface CoverageSublayer {
  /** Name of its tiles in the API. */
  tiles: string
  /** Its own switch below the group. Missing when it is the only one of the group. */
  toggle?: {
    /** Key in the state that is stored in the browser. */
    key: string
    labelKey: string
    onByDefault: boolean
  }
  /** Covers whole areas and is drawn below the others of the group. */
  underlay?: true
}

export interface CoverageGroup {
  key: CoverageGroupKey
  /** Key of its entry in the order of the layers, which is stored too. */
  entryKey: string
  labelKey: string
  /** Colour of the dot in the layer list. */
  dot: string
  /** In the order of the layer list. */
  sublayers: CoverageSublayer[]
}

export const COVERAGE_GROUPS: CoverageGroup[] = [
  {
    key: 'nature',
    entryKey: 'coverage-nature',
    labelKey: 'map.layers.coverage.nature',
    dot: 'bg-green-500',
    sublayers: [
      { tiles: 'forest', toggle: { key: 'forest', labelKey: 'map.layers.coverage.forest', onByDefault: true } },
      { tiles: 'water', toggle: { key: 'water', labelKey: 'map.layers.coverage.water', onByDefault: true } },
      {
        tiles: 'river_proximity',
        toggle: { key: 'riverProximity', labelKey: 'map.layers.coverage.riverProximity', onByDefault: true },
      },
      {
        tiles: 'protected',
        toggle: { key: 'protected', labelKey: 'map.layers.coverage.protected', onByDefault: true },
      },
      {
        tiles: 'landuse',
        toggle: { key: 'landuse', labelKey: 'map.layers.coverage.landuse', onByDefault: false },
        underlay: true,
      },
    ],
  },
  {
    key: 'noise',
    entryKey: 'coverage-noise',
    labelKey: 'map.layers.coverage.noise',
    dot: 'bg-purple-500',
    sublayers: [{ tiles: 'noise' }],
  },
  {
    key: 'trafficUrban',
    entryKey: 'coverage-traffic',
    labelKey: 'map.layers.coverage.trafficUrban',
    dot: 'bg-orange-500',
    sublayers: [
      { tiles: 'traffic', toggle: { key: 'traffic', labelKey: 'map.layers.coverage.traffic', onByDefault: true } },
      {
        tiles: 'urbanization',
        toggle: { key: 'urbanization', labelKey: 'map.layers.coverage.urbanization', onByDefault: true },
        underlay: true,
      },
    ],
  },
]

/** The sublayers of a group from the lowest to the highest on the map. */
export function coverageDrawingOrder({ sublayers }: CoverageGroup): CoverageSublayer[] {
  return [...sublayers.filter(layer => layer.underlay), ...sublayers.filter(layer => !layer.underlay)]
}

export const coverageSourceId = ({ tiles }: CoverageSublayer): string => `coverage-${tiles}`

/** Id of the sublayer on the map. */
export const coverageLayerId = ({ tiles }: CoverageSublayer): string => `coverage-${tiles}-layer`

/** Key under which administrators show or hide the sublayer for everybody. */
export const coverageVisibilityKey = ({ tiles }: CoverageSublayer): string => `coverage_${tiles}`
