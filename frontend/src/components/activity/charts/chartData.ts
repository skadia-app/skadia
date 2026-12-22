import { type StreamPoint } from '@/api/types'
import { re3GradeAdjustedSpeed } from '@/lib/re3'

export type ChartData = ReturnType<typeof buildChartData>

/** Convert m/s to min/km. Returns NaN for speeds ≤ 0.3 m/s (stationary noise). */
function msToMinPerKm(ms: number | null | undefined): number {
  return ms != null && ms > 0.3 ? 1000 / ms / 60 : NaN
}

export function buildChartData(streams: StreamPoint[]) {
  const distanceKm: number[] = []
  const elapsedMin: number[] = []
  const altitude: number[] = []
  const grade: number[] = []
  const heartRate: number[] = []
  const power: number[] = []
  const cadence: number[] = []
  const speed: number[] = []
  const speedMs: number[] = []
  const temperature: number[] = []
  const coreTemperature: number[] = []
  const groundContactTime: number[] = []
  const verticalOscillation: number[] = []
  const stepLength: number[] = []
  const torqueEffL: number[] = []
  const torqueEffR: number[] = []
  const pedalSmL: number[] = []
  const pedalSmR: number[] = []
  const motorPower: number[] = []
  const batteryLevel: number[] = []
  const travelRange: number[] = []
  const depth: number[] = []
  const cycleLength: number[] = []
  const grit: number[] = []
  const flow: number[] = []
  const potentialStamina: number[] = []
  const staminaCurrent: number[] = []
  const pressure: number[] = []
  const garminGapMinKm: number[] = []
  const re3Gap: number[] = []
  const strydNgpMinKm: number[] = []
  const corosEffortPaceMinKm: number[] = []
  const strydPower: number[] = []
  const ndlMin: number[] = []
  const cnsPct: number[] = []
  const n2Pct: number[] = []
  const decoStopM: number[] = []
  const po2: number[] = []
  const runningSmoothness: number[] = []

  const t0 = streams.length > 0 ? new Date(streams[0].time).getTime() : 0

  for (const s of streams) {
    distanceKm.push(
      s.distance_m != null ? s.distance_m / 1000 : distanceKm.length > 0 ? distanceKm[distanceKm.length - 1] : 0,
    )
    elapsedMin.push((new Date(s.time).getTime() - t0) / 60000)
    altitude.push(s.altitude_m ?? NaN)
    grade.push(s.grade_pct ?? NaN)
    heartRate.push(s.heart_rate ?? NaN)
    power.push(s.power_w ?? NaN)
    cadence.push(s.cadence ?? NaN)
    speed.push(s.speed_ms != null ? s.speed_ms * 3.6 : NaN)
    speedMs.push(s.speed_ms ?? NaN)
    temperature.push(s.temperature_c ?? NaN)
    coreTemperature.push(s.core_temperature_c ?? NaN)
    groundContactTime.push(s.ground_contact_time_ms ?? NaN)
    verticalOscillation.push(s.vertical_oscillation_mm != null ? s.vertical_oscillation_mm / 10 : NaN)
    stepLength.push(s.step_length_mm != null ? s.step_length_mm / 1000 : NaN)
    torqueEffL.push(s.left_torque_effectiveness_pct ?? NaN)
    torqueEffR.push(s.right_torque_effectiveness_pct ?? NaN)
    pedalSmL.push(s.left_pedal_smoothness_pct ?? NaN)
    pedalSmR.push(s.right_pedal_smoothness_pct ?? NaN)
    motorPower.push(s.motor_power_w ?? NaN)
    batteryLevel.push(s.ebike_battery_level_pct ?? NaN)
    travelRange.push(s.ebike_travel_range_km ?? NaN)
    depth.push(s.depth_m ?? NaN)
    // Clamp: values > 50m are FIT parser artifacts (real stroke distance is 0.5–15m)
    cycleLength.push(
      s.cycle_length_m != null && s.cycle_length_m > 0 && s.cycle_length_m <= 50 ? s.cycle_length_m : NaN,
    )
    grit.push(s.grit ?? NaN)
    flow.push(s.flow ?? NaN)
    potentialStamina.push(s.potential_stamina ?? NaN)
    staminaCurrent.push(s.stamina ?? NaN)
    pressure.push(s.absolute_pressure_pa != null ? s.absolute_pressure_pa / 100 : NaN) // Pa → hPa

    // GAP comparison: Pace, Garmin GAP, RE3 GAP — all in min/km
    const speedVal = s.speed_ms ?? 0
    garminGapMinKm.push(s.gap_speed_ms != null && s.gap_speed_ms > 0 ? 1000 / s.gap_speed_ms / 60 : NaN)
    if (speedVal > 0 && s.grade_pct != null) {
      const gradeVal = s.grade_pct / 100
      const gasMs = re3GradeAdjustedSpeed(speedVal, gradeVal)
      re3Gap.push(gasMs > 0 ? 1000 / gasMs / 60 : NaN)
    } else {
      re3Gap.push(NaN)
    }

    // Stryd developer fields
    strydNgpMinKm.push(msToMinPerKm(s.developer_fields?.['ngp'] as number | undefined))

    // Coros developer fields — "Effort Pace" in m/s like GAP
    corosEffortPaceMinKm.push(msToMinPerKm(s.developer_fields?.['Effort Pace'] as number | undefined))
    const strydPowerVal = s.developer_fields?.['Power'] as number | undefined
    // 0 W is a measurement; values beyond the stored range are placeholders.
    strydPower.push(strydPowerVal != null && strydPowerVal >= 0 && strydPowerVal <= 32767 ? strydPowerVal : NaN)

    // Deco data (diving)
    ndlMin.push(s.ndl_time_s != null ? Math.min(Math.round(s.ndl_time_s / 60), 60) : NaN)
    cnsPct.push(s.cns_load_pct ?? NaN)
    n2Pct.push(s.n2_load_pct ?? NaN)
    decoStopM.push((s.next_stop_depth_m ?? 0) > 0 ? s.next_stop_depth_m! : NaN)
    po2.push(s.po2 != null && s.po2 > 0 ? s.po2 : NaN)
    runningSmoothness.push(s.running_smoothness_pct ?? NaN)
  }

  // A sensor that never rises above 0 W measured nothing. If the foot pod
  // supplies the power of the activity, a second line would only repeat it.
  if (!strydPower.some((v, i) => v > 0 && Math.round(v) !== power[i])) strydPower.fill(NaN)

  const rawMax = finiteMinMax(distanceKm)?.max ?? 1
  const maxDist = Math.ceil(rawMax * 10) / 10
  const maxElapsed = elapsedMin.length > 0 ? Math.ceil(elapsedMin[elapsedMin.length - 1]) : 0

  return {
    distanceKm,
    elapsedMin,
    altitude,
    grade,
    heartRate,
    power,
    cadence,
    speed,
    speedMs,
    temperature,
    coreTemperature,
    groundContactTime,
    verticalOscillation,
    stepLength,
    torqueEffL,
    torqueEffR,
    pedalSmL,
    pedalSmR,
    motorPower,
    batteryLevel,
    travelRange,
    depth,
    cycleLength,
    grit,
    flow,
    potentialStamina,
    staminaCurrent,
    pressure,
    garminGapMinKm,
    re3Gap,
    strydNgpMinKm,
    corosEffortPaceMinKm,
    strydPower,
    ndlMin,
    cnsPct,
    n2Pct,
    decoStopM,
    po2,
    runningSmoothness,
    maxDist,
    maxElapsed,
  }
}

export function hasValidData(arr: number[]): boolean {
  return arr.some(v => !isNaN(v))
}

/**
 * Finite min/max without `Math.min(...arr)` — that form explodes the JS argument stack
 * around 100k+ elements (24h 1Hz activities). Loop-based, NaN/infinity-safe.
 * Returns null if no finite values exist.
 */
export function finiteMinMax(arr: ArrayLike<number>): { min: number; max: number } | null {
  let min = Infinity
  let max = -Infinity
  for (let i = 0; i < arr.length; i++) {
    const v = arr[i]
    if (Number.isFinite(v)) {
      if (v < min) min = v
      if (v > max) max = v
    }
  }
  return min === Infinity ? null : { min, max }
}

// Pad in integer tenths so rounding cannot put a tick just outside the axis bounds.
export function paddedAxisRange(min: number, max: number, paddingTenths: number) {
  return {
    min: Math.max(0, (Math.floor(min * 10) - paddingTenths) / 10),
    max: (Math.ceil(max * 10) + paddingTenths) / 10,
  }
}

export function calcAltitudeYRange(values: number[]): { min: number; max: number } | undefined {
  const mm = finiteMinMax(values)
  if (!mm) return undefined
  const actualMin = mm.min
  const actualMax = mm.max
  const range = actualMax - actualMin
  const padding = Math.max(5, range * 0.12)
  let yMin = actualMin - padding
  let yMax = actualMax + padding
  const minRange = 50
  if (yMax - yMin < minRange) {
    const center = (yMin + yMax) / 2
    yMin = center - minRange / 2
    yMax = center + minRange / 2
  }
  return { min: Math.floor(yMin), max: Math.ceil(yMax) }
}

export function convertFiniteValues(values: number[], convert: (value: number) => number): number[] {
  return values.map(value => (Number.isFinite(value) ? convert(value) : value))
}
