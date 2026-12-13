import {
  type UnitSystem,
  type UnitFormatOptions,
  distanceToDisplayValue,
  elevationToDisplayValue,
  distanceFromDisplayValue,
  elevationFromDisplayValue,
  distanceInputUnit,
  elevationInputUnit,
} from '@/lib/units'
import type { ConditionField, RuleUnit } from './catalog'

export const METERS_PER_MILE = 1609.344

const SPEED_INPUT_FIELDS = new Set([
  'avg_speed_ms',
  'max_speed_ms',
  'min_speed_ms',
  'weather_wind_speed_ms',
  'weather_wind_gusts_ms',
])
const PACE_INPUT_FIELDS = new Set(['avg_pace_min_km', 'min_pace_min_km', 'max_pace_min_km'])
const TEMPERATURE_INPUT_FIELDS = new Set([
  'avg_temperature_c',
  'min_temperature_c',
  'max_temperature_c',
  'weather_temp_c',
  'weather_temp_min_c',
  'weather_temp_max_c',
])

export function roundRuleNumber(value: number): number {
  return Number(value.toFixed(3))
}

function speedToDisplayValue(metersPerSecond: number, units: UnitSystem): number {
  const display = units === 'imperial' ? (metersPerSecond * 3600) / METERS_PER_MILE : metersPerSecond * 3.6
  return roundRuleNumber(display)
}

function speedFromDisplayValue(value: number, units: UnitSystem): number {
  const stored = units === 'imperial' ? (value * METERS_PER_MILE) / 3600 : value / 3.6
  return roundRuleNumber(stored)
}

function paceToDisplayValue(minutesPerKm: number, units: UnitSystem): number {
  return roundRuleNumber(units === 'imperial' ? minutesPerKm * (METERS_PER_MILE / 1000) : minutesPerKm)
}

function paceFromDisplayValue(value: number, units: UnitSystem): number {
  return roundRuleNumber(units === 'imperial' ? value / (METERS_PER_MILE / 1000) : value)
}

function temperatureToDisplayValue(celsius: number, units: UnitSystem): number {
  return roundRuleNumber(units === 'imperial' ? (celsius * 9) / 5 + 32 : celsius)
}

function temperatureFromDisplayValue(value: number, units: UnitSystem): number {
  return roundRuleNumber(units === 'imperial' ? ((value - 32) * 5) / 9 : value)
}

export function displayNumberValue(
  fieldDef: ConditionField,
  value: unknown,
  unitOptions: UnitFormatOptions,
): number | string {
  if (value === '' || value == null) return ''
  const numeric = Number(value)
  if (!Number.isFinite(numeric)) return ''
  if (fieldDef.unit === 'distance') return roundRuleNumber(distanceToDisplayValue(numeric, unitOptions.units))
  if (fieldDef.unit === 'length') return roundRuleNumber(elevationToDisplayValue(numeric, unitOptions.units))
  if (SPEED_INPUT_FIELDS.has(fieldDef.field)) return speedToDisplayValue(numeric, unitOptions.units)
  if (PACE_INPUT_FIELDS.has(fieldDef.field)) return paceToDisplayValue(numeric, unitOptions.units)
  if (TEMPERATURE_INPUT_FIELDS.has(fieldDef.field)) return temperatureToDisplayValue(numeric, unitOptions.units)
  return numeric
}

export function storedNumberValue(
  fieldDef: ConditionField,
  value: string,
  unitOptions: UnitFormatOptions,
): number | string {
  if (value === '') return ''
  const numeric = Number(value)
  if (!Number.isFinite(numeric)) return ''
  if (fieldDef.unit === 'distance') return roundRuleNumber(distanceFromDisplayValue(numeric, unitOptions.units))
  if (fieldDef.unit === 'length') return roundRuleNumber(elevationFromDisplayValue(numeric, unitOptions.units))
  if (SPEED_INPUT_FIELDS.has(fieldDef.field)) return speedFromDisplayValue(numeric, unitOptions.units)
  if (PACE_INPUT_FIELDS.has(fieldDef.field)) return paceFromDisplayValue(numeric, unitOptions.units)
  if (TEMPERATURE_INPUT_FIELDS.has(fieldDef.field)) return temperatureFromDisplayValue(numeric, unitOptions.units)
  return numeric
}

export function displayRangePart(fieldDef: ConditionField, value: string, unitOptions: UnitFormatOptions): string {
  const display = displayNumberValue(fieldDef, value, unitOptions)
  return display === '' ? '' : String(display)
}

export function storedRangePart(fieldDef: ConditionField, value: string, unitOptions: UnitFormatOptions): string {
  const stored = storedNumberValue(fieldDef, value, unitOptions)
  return stored === '' ? '' : String(stored)
}

export function unitLabel(unit: RuleUnit | undefined, unitOptions: UnitFormatOptions): string | null {
  switch (unit) {
    case 'seconds':
      return 's'
    case 'distance':
      return distanceInputUnit(unitOptions.units)
    case 'length':
      return elevationInputUnit(unitOptions.units)
    case 'speed':
      return unitOptions.units === 'imperial' ? 'mph' : 'km/h'
    case 'pace':
      return unitOptions.units === 'imperial' ? 'min/mi' : 'min/km'
    case 'temperature':
      return unitOptions.units === 'imperial' ? '°F' : '°C'
    case 'percent':
      return '%'
    case 'degrees':
      return '°'
    case 'bpm':
      return 'bpm'
    case 'rpm':
      return 'rpm'
    case 'watts':
      return 'W'
    default:
      return null
  }
}
