import type { BikeSetup } from '@/api/types'

function jsonValue(source: Record<string, unknown>, ...keys: string[]): string {
  for (const key of keys) {
    const value = source[key]
    if (value !== undefined && value !== null && value !== '') return String(value)
  }
  return ''
}

function jsonString(source: Record<string, unknown>, key: string): string {
  const value = source[key]
  return typeof value === 'string' ? value : ''
}

function tirePressureBarValue(source: Record<string, unknown>, barKey: string, psiKey: string): string {
  const barValue = source[barKey]
  if (barValue !== undefined && barValue !== null && barValue !== '') return String(barValue)

  const rawPsi = jsonValue(source, psiKey).trim()
  if (!rawPsi) return ''
  const psi = Number(rawPsi)
  if (!Number.isFinite(psi)) return ''
  const bar = psi / 14.5037738
  return String(Math.round(bar * 100) / 100)
}

function suspensionFields(source: Record<string, unknown>) {
  return {
    travel_mm: jsonValue(source, 'travel_mm'),
    pressure_psi: jsonValue(source, 'pressure_psi'),
    lsr: jsonValue(source, 'lsr'),
    hsr: jsonValue(source, 'hsr'),
    lsc: jsonValue(source, 'lsc'),
    hsc: jsonValue(source, 'hsc'),
    sag_pct: jsonValue(source, 'sag_pct'),
  }
}

// Keep the form's allowlist explicit. Only the displayed fields are written back.
export function bikeSetupFields(setup?: BikeSetup) {
  const rear = setup?.suspension_rear ?? {}
  const tires = setup?.tires ?? {}
  const contact = setup?.contact_points ?? {}
  const brakes = setup?.brakes ?? {}
  const drivetrain = setup?.drivetrain ?? {}
  return {
    suspension_front: suspensionFields(setup?.suspension_front ?? {}),
    suspension_rear: { ...suspensionFields(rear), flipchip_position: jsonString(rear, 'flipchip_position') },
    tires: {
      front_model: jsonValue(tires, 'front_model'),
      rear_model: jsonValue(tires, 'rear_model'),
      front_pressure_bar: tirePressureBarValue(tires, 'front_pressure_bar', 'front_pressure_psi'),
      rear_pressure_bar: tirePressureBarValue(tires, 'rear_pressure_bar', 'rear_pressure_psi'),
      front_width_in: jsonValue(tires, 'front_width_in', 'front_width_mm'),
      rear_width_in: jsonValue(tires, 'rear_width_in', 'rear_width_mm'),
    },
    contact_points: {
      saddle_height_mm: jsonValue(contact, 'saddle_height_mm'),
      saddle_model: jsonValue(contact, 'saddle_model'),
      stem_length_mm: jsonValue(contact, 'stem_length_mm'),
      handlebar_width_mm: jsonValue(contact, 'handlebar_width_mm'),
    },
    brakes: {
      front_pad_type: jsonValue(brakes, 'front_pad_type'),
      rear_pad_type: jsonValue(brakes, 'rear_pad_type'),
      front_rotor_mm: jsonValue(brakes, 'front_rotor_mm'),
      rear_rotor_mm: jsonValue(brakes, 'rear_rotor_mm'),
    },
    drivetrain: {
      chainring: jsonValue(drivetrain, 'chainring'),
      cassette: jsonValue(drivetrain, 'cassette'),
      chain_length: jsonValue(drivetrain, 'chain_length'),
    },
  }
}

export function serializeSetupSection(fields: Record<string, string>) {
  const result: Record<string, number | string> = {}
  for (const [key, raw] of Object.entries(fields)) {
    const value = raw.trim()
    if (!value) continue
    const numeric = Number(value)
    result[key] = Number.isNaN(numeric) ? value : numeric
  }
  return Object.keys(result).length ? result : null
}

export function serializeTires(fields: ReturnType<typeof bikeSetupFields>['tires'], original: BikeSetup['tires']) {
  const result = serializeSetupSection(fields)
  if (!original || !result) return result

  // The legacy mm inputs showed inch examples. Preserve unchanged widths without guessing the unit.
  for (const side of ['front', 'rear'] as const) {
    const inches = `${side}_width_in` as const
    const legacy = `${side}_width_mm`
    if (!jsonValue(original, inches) && fields[inches] && fields[inches] === jsonValue(original, legacy)) {
      result[legacy] = original[legacy]
      delete result[inches]
    }
  }
  return result
}
