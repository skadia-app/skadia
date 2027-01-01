import { cachedNumberFormat } from './numberFormat'

export type UnitSystem = 'metric' | 'imperial'

export interface UnitFormatOptions {
  units: UnitSystem
  locale: string
}

export interface LocaleFormatOptions {
  locale: string
}

export type FixedDisplayUnit = 'W' | 'bpm' | '%' | 'TSS' | 'FTP' | 'PMC' | 'HRV'

const METERS_PER_MILE = 1609.344
export const FEET_PER_METER = 3.280839895
const POUNDS_PER_KG = 2.2046226218
const MM_PER_INCH = 25.4

/**
 * Formats a number for display with the typographic minus sign (U+2212) the UI uses for negative values; locales
 * whose number format writes a hyphen-minus get the minus sign, others keep their own sign.
 */
export function formatDisplayNumber(format: Intl.NumberFormat, value: number): string {
  return format
    .formatToParts(value)
    .map(part => (part.type === 'minusSign' && part.value === '-' ? '\u2212' : part.value))
    .join('')
}

function formatNumber(value: number, locale: string, digits: number): string {
  return formatDisplayNumber(cachedNumberFormat(digits, locale), value)
}

function formatInteger(value: number, locale: string): string {
  return formatDisplayNumber(cachedNumberFormat({ maximumFractionDigits: 0 }, locale), Math.round(value))
}

/** A pace as m:ss, rounded to whole seconds. */
export function formatMinutesSeconds(seconds: number): string {
  const total = Math.round(seconds)
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`
}

export function formatDistance(meters: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatNumber(meters / METERS_PER_MILE, options.locale, 1)} mi`
  }
  return `${formatNumber(meters / 1000, options.locale, 1)} km`
}

/** Short distances in m or ft, longer ones in km or mi with `digits` decimals. */
export function formatDistanceCompact(meters: number, options: UnitFormatOptions, digits = 1): string {
  const absMeters = Math.abs(meters)
  if (options.units === 'imperial') {
    if (absMeters < METERS_PER_MILE) {
      return `${formatInteger(meters * FEET_PER_METER, options.locale)} ft`
    }
    return `${formatNumber(meters / METERS_PER_MILE, options.locale, digits)} mi`
  }
  if (absMeters < 1000) {
    return `${formatInteger(meters, options.locale)} m`
  }
  return `${formatNumber(meters / 1000, options.locale, digits)} km`
}

/** Two places on a route in km or mi with one decimal, for texts that name the unit once. */
export function formatDistanceRange(fromM: number, toM: number, options: UnitFormatOptions) {
  const place = (meters: number) => formatNumber(distanceToDisplayValue(meters, options.units), options.locale, 1)
  return { unit: distanceInputUnit(options.units), from: place(fromM), to: place(toM) }
}

export function formatShortLength(meters: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatNumber(meters * FEET_PER_METER, options.locale, 1)} ft`
  }
  return `${formatNumber(meters, options.locale, 2)} m`
}

/** Water depth and other heights of a few metres: one decimal in m, whole feet. */
export function formatDepth(meters: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') return formatElevation(meters, options)
  return `${formatNumber(meters, options.locale, 1)} m`
}

export function distanceToDisplayValue(meters: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return meters / METERS_PER_MILE
  }
  return meters / 1000
}

export function distanceFromDisplayValue(value: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return value * METERS_PER_MILE
  }
  return value * 1000
}

export function distanceInputUnit(units: UnitSystem): 'km' | 'mi' {
  return units === 'imperial' ? 'mi' : 'km'
}

/** A cost per kilometre as cost per 100 km, or per 100 mi; `distance` names that reference. */
export function costPerDistance(perKm: number | undefined, units: UnitSystem) {
  const metres = units === 'imperial' ? 100 * METERS_PER_MILE : 100_000
  return {
    cost: perKm === undefined ? undefined : (perKm * metres) / 1000,
    distance: `100 ${distanceInputUnit(units)}`,
  }
}

export function speedToDisplayValue(metersPerSecond: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return (metersPerSecond * 3600) / METERS_PER_MILE
  }
  return metersPerSecond * 3.6
}

export function speedFromDisplayValue(value: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return (value * METERS_PER_MILE) / 3600
  }
  return value / 3.6
}

export function speedDisplayUnit(units: UnitSystem): 'km/h' | 'mph' {
  return units === 'imperial' ? 'mph' : 'km/h'
}

export function paceToDisplayValue(secondsPerKm: number, units: UnitSystem): number {
  const minutesPerKm = secondsPerKm / 60
  if (units === 'imperial') {
    return minutesPerKm * (METERS_PER_MILE / 1000)
  }
  return minutesPerKm
}

export function paceDisplayUnit(units: UnitSystem): 'min/km' | 'min/mi' {
  return units === 'imperial' ? 'min/mi' : 'min/km'
}

export function elevationToDisplayValue(meters: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return meters * FEET_PER_METER
  }
  return meters
}

export function elevationFromDisplayValue(value: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return value / FEET_PER_METER
  }
  return value
}

export function elevationInputUnit(units: UnitSystem): 'm' | 'ft' {
  return units === 'imperial' ? 'ft' : 'm'
}

export function weightToDisplayValue(kg: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return kg * POUNDS_PER_KG
  }
  return kg
}

export function weightFromDisplayValue(value: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return value / POUNDS_PER_KG
  }
  return value
}

export function weightInputUnit(units: UnitSystem): 'kg' | 'lb' {
  return units === 'imperial' ? 'lb' : 'kg'
}

export function formatElevation(meters: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatInteger(meters * FEET_PER_METER, options.locale)} ft`
  }
  return `${formatInteger(meters, options.locale)} m`
}

export function formatSpeed(metersPerSecond: number, options: UnitFormatOptions, digits = 1): string {
  return `${formatNumber(speedToDisplayValue(metersPerSecond, options.units), options.locale, digits)} ${speedDisplayUnit(options.units)}`
}

export function formatPace(secondsPerKm: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatMinutesSeconds(secondsPerKm * (METERS_PER_MILE / 1000))} min/mi`
  }
  return `${formatMinutesSeconds(secondsPerKm)} min/km`
}

export function formatWeight(kg: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatNumber(kg * POUNDS_PER_KG, options.locale, 1)} lb`
  }
  return `${formatNumber(kg, options.locale, 1)} kg`
}

export function formatTemperature(celsius: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatInteger((celsius * 9) / 5 + 32, options.locale)} °F`
  }
  return `${formatInteger(celsius, options.locale)} °C`
}

export function formatPrecipitation(millimeters: number, options: UnitFormatOptions): string {
  if (options.units === 'imperial') {
    return `${formatNumber(millimeters / MM_PER_INCH, options.locale, 2)} in`
  }
  return `${formatNumber(millimeters, options.locale, 1)} mm`
}

export function temperatureToDisplayValue(celsius: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return (celsius * 9) / 5 + 32
  }
  return celsius
}

export function temperatureFromDisplayValue(value: number, units: UnitSystem): number {
  if (units === 'imperial') {
    return ((value - 32) * 5) / 9
  }
  return value
}

export function temperatureDisplayUnit(units: UnitSystem): '°C' | '°F' {
  return units === 'imperial' ? '°F' : '°C'
}

export function fixedDisplayUnit(unit: FixedDisplayUnit, _units: UnitSystem): FixedDisplayUnit {
  return unit
}

export function formatPower(watts: number, options: LocaleFormatOptions): string {
  return `${formatInteger(watts, options.locale)} W`
}

export function formatHeartRate(bpm: number, options: LocaleFormatOptions): string {
  return `${formatInteger(bpm, options.locale)} bpm`
}

export function formatPercent(value: number, options: LocaleFormatOptions, digits = 1): string {
  return `${formatNumber(value, options.locale, digits)} %`
}
