import type { BikeSetup } from '@/api/types'
import { parseSignedDecimal } from '@/lib/decimalInput'
import { convertUnit, technicalNumber } from '@/lib/technicalUnits'

/** The first recorded value as text; numbers in the notation of the language, as the fields take them back. */
function jsonValue(source: Record<string, unknown>, language: string, ...keys: string[]): string {
  for (const key of keys) {
    const value = source[key]
    if (typeof value === 'number') return technicalNumber(value, language, false)
    if (value !== undefined && value !== null && value !== '') return String(value)
  }
  return ''
}

/** The number a field holds, with either decimal separator; other entries stay text. */
function fieldValue(text: string): number | string {
  const value = text.trim()
  const number = parseSignedDecimal(value)
  return Number.isNaN(number) ? value : number
}

function jsonString(source: Record<string, unknown>, key: string): string {
  const value = source[key]
  return typeof value === 'string' ? value : ''
}

function tirePressureBarValue(
  source: Record<string, unknown>,
  language: string,
  barKey: string,
  psiKey: string,
): string {
  const bar = jsonValue(source, language, barKey)
  if (bar) return bar
  const psi = fieldValue(jsonValue(source, language, psiKey))
  if (typeof psi !== 'number') return ''
  return technicalNumber(Math.round((convertUnit(psi, 'psi', 'bar') ?? 0) * 100) / 100, language, false)
}

export const springRateUnits = ['lb_per_in', 'n_per_mm']

export type SuspensionFields = ReturnType<typeof suspensionFields>

function suspensionFields(source: Record<string, unknown>, language: string) {
  return {
    spring_type: jsonString(source, 'spring_type'),
    travel_mm: jsonValue(source, language, 'travel_mm'),
    pressure_psi: jsonValue(source, language, 'pressure_psi'),
    spring_rate: jsonValue(source, language, 'spring_rate'),
    spring_rate_unit: jsonString(source, 'spring_rate_unit'),
    preload_turns: jsonValue(source, language, 'preload_turns'),
    lsr: jsonValue(source, language, 'lsr'),
    hsr: jsonValue(source, language, 'hsr'),
    lsc: jsonValue(source, language, 'lsc'),
    hsc: jsonValue(source, language, 'hsc'),
    sag_pct: jsonValue(source, language, 'sag_pct'),
  }
}

// Keep the form's allowlist explicit. Only the displayed fields are written back.
export function bikeSetupFields(setup: BikeSetup | undefined, language: string) {
  const rear = setup?.suspension_rear ?? {}
  const tires = setup?.tires ?? {}
  const contact = setup?.contact_points ?? {}
  const brakes = setup?.brakes ?? {}
  const drivetrain = setup?.drivetrain ?? {}
  return {
    suspension_front: suspensionFields(setup?.suspension_front ?? {}, language),
    suspension_rear: { ...suspensionFields(rear, language), flipchip_position: jsonString(rear, 'flipchip_position') },
    tires: {
      front_model: jsonValue(tires, language, 'front_model'),
      rear_model: jsonValue(tires, language, 'rear_model'),
      front_pressure_bar: tirePressureBarValue(tires, language, 'front_pressure_bar', 'front_pressure_psi'),
      rear_pressure_bar: tirePressureBarValue(tires, language, 'rear_pressure_bar', 'rear_pressure_psi'),
      front_width_in: jsonValue(tires, language, 'front_width_in', 'front_width_mm'),
      rear_width_in: jsonValue(tires, language, 'rear_width_in', 'rear_width_mm'),
    },
    contact_points: {
      saddle_height_mm: jsonValue(contact, language, 'saddle_height_mm'),
      saddle_model: jsonValue(contact, language, 'saddle_model'),
      stem_length_mm: jsonValue(contact, language, 'stem_length_mm'),
      handlebar_width_mm: jsonValue(contact, language, 'handlebar_width_mm'),
    },
    brakes: {
      front_pad_type: jsonValue(brakes, language, 'front_pad_type'),
      rear_pad_type: jsonValue(brakes, language, 'rear_pad_type'),
      front_rotor_mm: jsonValue(brakes, language, 'front_rotor_mm'),
      rear_rotor_mm: jsonValue(brakes, language, 'rear_rotor_mm'),
    },
    drivetrain: {
      chainring: jsonValue(drivetrain, language, 'chainring'),
      cassette: jsonValue(drivetrain, language, 'cassette'),
      chain_length: jsonValue(drivetrain, language, 'chain_length'),
    },
  }
}

export function serializeSetupSection(fields: Record<string, string>) {
  const result: Record<string, number | string> = {}
  for (const [key, raw] of Object.entries(fields)) {
    if (raw.trim()) result[key] = fieldValue(raw)
  }
  return Object.keys(result).length ? result : null
}

/** Only the values of the chosen spring type; a setup without one keeps its pressure. */
export function serializeSuspension(fields: SuspensionFields) {
  const { pressure_psi, spring_rate, spring_rate_unit, preload_turns, ...shared } = fields
  return serializeSetupSection({
    ...shared,
    ...(fields.spring_type === 'coil'
      ? { spring_rate, spring_rate_unit: spring_rate ? spring_rate_unit || springRateUnits[0] : '', preload_turns }
      : { pressure_psi }),
  })
}

export function serializeTires(fields: ReturnType<typeof bikeSetupFields>['tires'], original: BikeSetup['tires']) {
  const result = serializeSetupSection(fields)
  if (!original || !result) return result

  // The legacy mm inputs showed inch examples. Preserve unchanged widths without guessing the unit.
  for (const side of ['front', 'rear'] as const) {
    const inches = `${side}_width_in` as const
    const legacy = `${side}_width_mm`
    const recorded = original[legacy]
    if (original[inches] == null && recorded != null && fieldValue(fields[inches]) === fieldValue(String(recorded))) {
      result[legacy] = original[legacy]
      delete result[inches]
    }
  }
  return result
}
