import { isRecord } from '@/lib/isRecord'
import { clearMeasurement, measurementKey } from '@/lib/measurementSession'
import { validProfileScalar } from '@/lib/routingProfiles'
import { modifierKeysForCapability } from '@/lib/sportModifiers'
import { validateLine } from './geometry'
import type { Measurement, WayProfile } from './types'

export { useMeasurementRevision } from '@/lib/measurementSession'

const modifiers = new Set<string>(modifierKeysForCapability('modifier_filter'))

function named(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

function validPredicate(value: unknown): boolean {
  return (
    isRecord(value) &&
    named(value.sport) &&
    (value.sub_type === undefined || typeof value.sub_type === 'string') &&
    Object.keys(value).every(key => key === 'sport' || key === 'sub_type')
  )
}

function validOption(key: string, value: unknown): boolean {
  // Full profiles may include the imported name. Unset editor fields are omitted in JSON.
  if (value === undefined) return true
  if (key === 'profile' || key === 'name') return named(value)
  if (key === 'sport_types') return Array.isArray(value) && value.every(named)
  if (key === 'predicates') return Array.isArray(value) && value.every(validPredicate)
  if (key === 'modifier_filters')
    return isRecord(value) && Object.entries(value).every(([k, v]) => modifiers.has(k) && typeof v === 'boolean')
  return validProfileScalar(key, value)
}

// Availability is checked separately. Keep an unavailable profile intact so
// the user can choose another one without losing the measured line.
function validProfile(value: unknown): value is WayProfile {
  if (!isRecord(value) || Object.keys(value).length !== 2) return false
  if (value.engine === 'brouter') return named(value.name)
  const config = value.config
  return (
    value.engine === 'badrouter' &&
    isRecord(config) &&
    named(config.profile) &&
    Object.entries(config).every(([key, option]) => validOption(key, option))
  )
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
