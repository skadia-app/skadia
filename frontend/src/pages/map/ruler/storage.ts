import { isRecord } from '@/lib/isRecord'
import { clearMeasurement, measurementKey } from '@/lib/measurementSession'
import { validProfileConfig } from '@/lib/routingProfiles'
import { validateLine } from './geometry'
import type { Measurement, WayProfile } from './types'

export { useMeasurementRevision } from '@/lib/measurementSession'

// Availability is checked separately. Keep an unavailable profile intact so
// the user can choose another one without losing the measured line.
function validProfile(value: unknown): value is WayProfile {
  if (!isRecord(value) || Object.keys(value).length !== 2) return false
  if (value.engine === 'brouter') return typeof value.name === 'string' && value.name.trim().length > 0
  return value.engine === 'badrouter' && validProfileConfig(value.config)
}

function decode(value: unknown): Measurement | null {
  if (!isRecord(value)) return null
  const { points, closed, mode, elevation, profile } = value
  if (
    !Array.isArray(points) ||
    !points.length ||
    typeof closed !== 'boolean' ||
    typeof elevation !== 'boolean' ||
    (mode !== 'air' && mode !== 'ways') ||
    !((profile === null && mode === 'air') || validProfile(profile)) ||
    validateLine(points, closed)
  )
    return null
  return { points: points.map(({ lat, lng }) => ({ lat, lng })), closed, mode, elevation, profile }
}

export function readMeasurement(userId: string): Measurement | null {
  try {
    const key = measurementKey(userId, false)
    const raw = key && sessionStorage.getItem(key)
    if (!raw) return null
    const saved: unknown = JSON.parse(raw)
    return isRecord(saved) && saved.version === 1 ? decode(saved.measurement) : null
  } catch {
    return null
  }
}

export function writeMeasurement(userId: string, value: Measurement): boolean {
  if (!value.points.length) return clearMeasurement(userId)
  try {
    const key = measurementKey(userId, true)
    if (!key) return false
    const measurement = decode(value)
    if (!measurement) {
      clearMeasurement(userId)
      return false
    }
    sessionStorage.setItem(key, JSON.stringify({ version: 1, measurement }))
    return true
  } catch {
    // A previous, smaller snapshot may still fit when the new one exceeds quota.
    clearMeasurement(userId)
    return false
  }
}
