import type { StreamPoint } from '@/api/types'
import type { MotionProfile } from '@/lib/colorScaleRanges'

export type XMode = 'distance' | 'time'

export type MetricFieldKey = 'altitude' | 'heartRate' | 'power' | 'cadence' | 'speed' | 'temperature'

type ChartMetrics = Record<MetricFieldKey, number[]>

interface ChartXAxis {
  sourceIndices: number[]
  distanceKm: number[]
  elapsedMin: number[]
  maxDist: number
  maxElapsed: number
}

export type ChartData = ChartMetrics & ChartXAxis

export interface StreamDef {
  key: MetricFieldKey
  label: string
  unit: string
  color: string
  yAxisIndex: number
}

interface StreamLabels {
  cadenceFoot: string
  cadencePaddle: string
  cadenceDefault: string
  altitude: string
  heartRate: string
  power: string
  speed: string
  temperature: string
}

export function buildAllStreams(
  motionProfile: MotionProfile,
  labels: StreamLabels,
  units: { elevation: string; speed: string; temperature: string },
): StreamDef[] {
  const cadenceLabel = motionProfile.cadence.startsWith('foot_')
    ? labels.cadenceFoot
    : motionProfile.cadence === 'paddle'
      ? labels.cadencePaddle
      : labels.cadenceDefault
  const cadenceUnit = motionProfile.cadence.startsWith('foot_')
    ? 'spm'
    : motionProfile.cadence === 'paddle'
      ? 'spm'
      : 'rpm'

  return [
    { key: 'altitude', label: labels.altitude, unit: units.elevation, color: '#22c55e', yAxisIndex: 0 },
    { key: 'heartRate', label: labels.heartRate, unit: 'bpm', color: '#ef4444', yAxisIndex: 1 },
    { key: 'power', label: labels.power, unit: 'W', color: '#a855f7', yAxisIndex: 2 },
    { key: 'cadence', label: cadenceLabel, unit: cadenceUnit, color: '#f97316', yAxisIndex: 3 },
    { key: 'speed', label: labels.speed, unit: units.speed, color: '#3b82f6', yAxisIndex: 4 },
    { key: 'temperature', label: labels.temperature, unit: units.temperature, color: '#06b6d4', yAxisIndex: 5 },
  ]
}

export function buildChartData(streams: StreamPoint[], xMode: XMode = 'distance'): ChartData {
  const sourceIndices: number[] = []
  const distanceKm: number[] = []
  const elapsedMin: number[] = []
  const altitude: number[] = []
  const heartRate: number[] = []
  const power: number[] = []
  const cadence: number[] = []
  const speed: number[] = []
  const temperature: number[] = []

  const t0 = streams.length > 0 ? new Date(streams[0].time).getTime() : 0

  // Distance mode collapses identical distance_m samples; time mode retains pauses. Last-non-NaN
  // wins per metric; all-NaN stays NaN so connectNulls:false keeps gaps.
  let lastDist: number | null = null
  for (const [sourceIndex, s] of streams.entries()) {
    const dist: number = s.distance_m != null ? s.distance_m / 1000 : (lastDist ?? 0)
    if (xMode === 'distance' && lastDist !== null && dist === lastDist) {
      const idx = distanceKm.length - 1
      // Also advance elapsedMin so maxElapsed reflects the full recording duration
      // even for stationary recordings where all distance_m=0.
      sourceIndices[idx] = sourceIndex
      elapsedMin[idx] = (new Date(s.time).getTime() - t0) / 60000
      if (s.altitude_m != null) altitude[idx] = s.altitude_m
      if (s.heart_rate != null) heartRate[idx] = s.heart_rate
      if (s.power_w != null) power[idx] = s.power_w
      if (s.cadence != null) cadence[idx] = s.cadence
      if (s.speed_ms != null) speed[idx] = s.speed_ms * 3.6
      if (s.temperature_c != null) temperature[idx] = s.temperature_c
      continue
    }
    sourceIndices.push(sourceIndex)
    distanceKm.push(dist)
    elapsedMin.push((new Date(s.time).getTime() - t0) / 60000)
    altitude.push(s.altitude_m ?? NaN)
    heartRate.push(s.heart_rate ?? NaN)
    power.push(s.power_w ?? NaN)
    cadence.push(s.cadence ?? NaN)
    speed.push(s.speed_ms != null ? s.speed_ms * 3.6 : NaN)
    temperature.push(s.temperature_c ?? NaN)
    lastDist = dist
  }

  let rawMax: number | null = null
  for (const distance of distanceKm) {
    if (Number.isFinite(distance)) rawMax = rawMax === null ? distance : Math.max(rawMax, distance)
  }
  const maxDist = Math.ceil((rawMax ?? 1) * 10) / 10
  const maxElapsed = elapsedMin.length > 0 ? Math.ceil(elapsedMin[elapsedMin.length - 1]) : 0

  return {
    sourceIndices,
    distanceKm,
    elapsedMin,
    altitude,
    heartRate,
    power,
    cadence,
    speed,
    temperature,
    maxDist,
    maxElapsed,
  }
}

export function hasValidData(arr: number[]): boolean {
  return arr.some(v => !isNaN(v))
}

export function formatElapsed(minutes: number, maxMinutes: number): string {
  if (maxMinutes < 60) return `${Math.round(minutes)}\u202fmin`
  const h = Math.floor(minutes / 60)
  const m = Math.round(minutes % 60)
  if (h === 0) return `${m}\u202fmin`
  return `${h}h${m.toString().padStart(2, '0')}`
}

/**
 * Binary-search the nearest index in a sorted numeric array.
 * Used to map chart coordRange values back to stream indices for useMetricColoring.
 */
export function findNearestIdx(arr: number[], value: number): number {
  let lo = 0,
    hi = arr.length - 1
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (arr[mid] < value) lo = mid + 1
    else hi = mid
  }
  return lo
}
