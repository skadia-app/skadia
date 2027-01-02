import type { CoordRange } from '@/api/routes'
import { rangeLine } from './coordRanges'
import { cumulativeDistancesM } from './geoUtils'

const SAC_ORDER = ['T1', 'T2', 'T3', 'T4', 'T5', 'T6'] as const
const MTB_ORDER = ['S0', 'S1', 'S2', 'S3', 'S4', 'S5', 'S6'] as const
const VF_ORDER = ['K1', 'K2', 'K3', 'K4', 'K5', 'K6'] as const

export interface ScaleBadgeLevel {
  level: string // "T1".."T6" for SAC, "S0".."S6" for MTB
  pct: number // 0-1 share of route length
  km: number // cumulative distance in km
}

function rangeLengthM(coords: number[][], range: CoordRange): number {
  return cumulativeDistancesM(rangeLine(coords, range) ?? []).at(-1) ?? 0
}

/**
 * Aggregates backend Coord-Ranges into per-level distance breakdown.
 * No threshold — outdoor-safety invariant I8 requires every non-zero level
 * to be visible in the badge (a 5m T6 passage may be life-threatening).
 */
export function aggregateScaleLevels(
  ranges: Record<string, CoordRange[]> | undefined,
  coordinates: number[][] | null,
  kind: 'sac' | 'mtb' | 'vf',
): { maxLevel: string | null; breakdown: ScaleBadgeLevel[] } {
  if (!ranges || !coordinates || coordinates.length < 2) {
    return { maxLevel: null, breakdown: [] }
  }
  const order = kind === 'sac' ? SAC_ORDER : kind === 'mtb' ? MTB_ORDER : VF_ORDER
  const perLevelM: Record<string, number> = {}
  let totalM = 0

  for (const level of order) {
    const levelRanges = ranges[level]
    if (!levelRanges || levelRanges.length === 0) continue
    let sum = 0
    for (const r of levelRanges) sum += rangeLengthM(coordinates, r)
    if (sum > 0) {
      perLevelM[level] = sum
      totalM += sum
    }
  }

  const breakdown: ScaleBadgeLevel[] = []
  let maxLevel: string | null = null
  for (const level of order) {
    const m = perLevelM[level]
    if (!m) continue
    breakdown.push({
      level,
      pct: totalM > 0 ? m / totalM : 0,
      km: m / 1000,
    })
    maxLevel = level // order is ascending; last present = hardest
  }

  return { maxLevel, breakdown }
}
