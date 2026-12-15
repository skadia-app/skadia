import { type StreamPoint, type ActivityEvent } from '@/api/types'
import { type ChartData } from './chartData'

export type XMode = 'distance' | 'time'

export interface SplitMarker {
  /** Elapsed minutes from start of merged stream */
  elapsedMin: number
  /** Distance in km from start of merged stream */
  distanceKm: number
  /** Label shown above the line, e.g. "🏊→🚴" */
  label: string
}

export interface SunMarkLine {
  xAxis: number
  label: string
  color: string
  type: 'sunrise' | 'sunset'
}

export interface GearPoint {
  /** X-axis value (km or elapsed minutes) */
  xVal: number
  /** Front chainring tooth count */
  frontGear: number
  /** Rear sprocket tooth count */
  rearGear: number
  /** Front gear position number (1 = small, 2 = large) */
  frontGearNum: number
  /** Rear gear position number (1 = smallest/hardest, n = largest/easiest) */
  rearGearNum: number
}

export function getChartAxis(data: ChartData, xMode: XMode) {
  return xMode === 'distance'
    ? { xData: data.distanceKm, xMax: data.maxDist }
    : { xData: data.elapsedMin, xMax: data.maxElapsed }
}

export function computeSunMarkLines(
  streams: StreamPoint[],
  data: ChartData,
  xMode: XMode,
  sunriseAt?: string | null,
  sunsetAt?: string | null,
): SunMarkLine[] {
  if (streams.length === 0) return []
  const marks: SunMarkLine[] = []

  const t0 = new Date(streams[0].time).getTime()
  const tEnd = new Date(streams[streams.length - 1].time).getTime()

  const addMark = (iso: string, label: string, color: string, markType: 'sunrise' | 'sunset') => {
    const t = new Date(iso).getTime()
    if (t < t0 || t > tEnd) return
    // Keep the earlier sample on a tie, even for irregular timestamps.
    let bestIdx = 0
    let bestDiff = Math.abs(new Date(streams[0].time).getTime() - t)
    for (let i = 1; i < streams.length; i++) {
      const d = Math.abs(new Date(streams[i].time).getTime() - t)
      if (d < bestDiff) {
        bestDiff = d
        bestIdx = i
      }
    }
    const xVal = xMode === 'distance' ? data.distanceKm[bestIdx] : data.elapsedMin[bestIdx]
    marks.push({ xAxis: xVal, label, color, type: markType })
  }

  if (sunriseAt) addMark(sunriseAt, '\u2600', '#f59e0b', 'sunrise') // amber
  if (sunsetAt) addMark(sunsetAt, '\u263E', '#e67e22', 'sunset') // warm orange

  return marks
}

export function computeGearData(
  streams: StreamPoint[],
  data: ChartData,
  xMode: XMode,
  gearEvents: ActivityEvent[],
): GearPoint[] {
  if (streams.length === 0 || gearEvents.length === 0) return []

  // Pre-compute timestamps once — O(N) instead of O(N×M)
  const streamTimes = streams.map(s => new Date(s.time).getTime())
  const t0 = streamTimes[0]
  const tEnd = streamTimes[streamTimes.length - 1]

  const points: GearPoint[] = []

  for (const ev of gearEvents) {
    if (ev.front_gear == null || ev.rear_gear == null) continue
    const t = new Date(ev.timestamp).getTime()
    if (t < t0 || t > tEnd) continue

    // Binary search for closest stream index
    let lo = 0,
      hi = streamTimes.length - 1
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (streamTimes[mid] < t) lo = mid + 1
      else hi = mid
    }
    // A tie keeps the later sample so the gear change does not start early.
    const bestIdx = lo > 0 && Math.abs(streamTimes[lo - 1] - t) < Math.abs(streamTimes[lo] - t) ? lo - 1 : lo

    const xVal = xMode === 'distance' ? data.distanceKm[bestIdx] : data.elapsedMin[bestIdx]
    points.push({
      xVal,
      frontGear: ev.front_gear,
      rearGear: ev.rear_gear,
      frontGearNum: ev.front_gear_num ?? 0,
      rearGearNum: ev.rear_gear_num ?? 0,
    })
  }

  // Sort by X position
  points.sort((a, b) => a.xVal - b.xVal)
  return points
}

export function buildSplitMarkLines(splitMarkers: SplitMarker[] | undefined, xMode: XMode): Record<string, unknown>[] {
  if (!splitMarkers?.length) return []
  return splitMarkers.map(marker => ({
    xAxis: xMode === 'distance' ? marker.distanceKm : marker.elapsedMin,
    lineStyle: { color: '#94a3b8', type: 'dashed', width: 1, opacity: 0.8 },
    label: { show: true, position: 'insideStartTop', formatter: marker.label, fontSize: 10, color: '#94a3b8' },
  }))
}
