import type { TFunction } from 'i18next'
import { type UnitSystem, weightFromDisplayValue, weightToDisplayValue } from './units'
import { fmtNumber } from '@/lib/format'

/** Size of each unit in the first unit of its kind. Only units of one kind convert into each other. */
const kinds: readonly Readonly<Record<string, number>>[] = [
  { mm: 1, cm: 10, in: 25.4 },
  { bar: 1, psi: 0.0689475729316836 },
  { ml: 1, l: 1000 },
  { n_per_mm: 1, lb_per_in: 0.175126835246476 },
]

const symbols: Readonly<Record<string, string>> = { deg: '°', n_per_mm: 'N/mm', lb_per_in: 'lb/in' }
const counted = new Set(['clicks', 'turns', 'pieces'])

/** The unit as people write it, instead of its stored key. */
export function unitLabel(unit: string, t: TFunction): string {
  return counted.has(unit) ? t(`unitNumberInput.units.${unit}`) : (symbols[unit] ?? unit)
}

/**
 * The same physical quantity in another unit, or null when the units do not
 * convert. The result keeps full precision, so converting back returns the
 * number that was entered.
 */
export function convertUnit(value: number, from: string, to: string): number | null {
  if (from === to) return value
  const kind = kinds.find(units => from in units && to in units)
  if (!kind) return null
  const exact = Number(((value * kind[from]) / kind[to]).toPrecision(15))
  const short = Number(exact.toPrecision(12))
  // Drop only the rounding noise of the calculation, never real digits.
  return Math.abs(exact - short) <= Math.abs(exact) * 2e-14 ? short : exact
}

/**
 * A technical number in the notation of the language. Numbers people entered
 * stay complete; the long fractions of converted ones are shortened.
 */
export function technicalNumber(value: number, language: string, useGrouping = true): string {
  const entered = Math.abs(value - Number(value.toFixed(6))) <= Math.abs(value) * 1e-14
  const digits = entered ? 6 : Math.max(0, 3 - Math.floor(Math.log10(Math.abs(value))))
  return fmtNumber(value, { maximumFractionDigits: Math.min(digits, 20), useGrouping }, language)
}

/** The unit equipment and parts are weighed in: grams, or pounds for accounts with imperial units. */
const weightUnit = (units: UnitSystem) => (units === 'metric' ? 'g' : 'lb')

/** A stored weight in the account's unit; pounds with enough digits to tell every gram apart. */
export function weightNumber(grams: number, units: UnitSystem): number {
  return units === 'metric' ? grams : Number(weightToDisplayValue(grams / 1000, units).toFixed(4))
}

/** The stored grams of a weight in the account's unit, or nothing when it is too large to be stored. */
export function weightGrams(value: number, units: UnitSystem): number | undefined {
  const grams = Math.round(units === 'metric' ? value : 1000 * weightFromDisplayValue(value, units))
  return Number.isFinite(grams) && grams <= 2147483647 ? grams : undefined
}

/** A stored weight as text with its unit. */
export function weightText(grams: number, units: UnitSystem, language: string): string {
  return `${technicalNumber(weightNumber(grams, units), language)} ${weightUnit(units)}`
}

/** The name of a field that takes a weight, with the unit it is entered in. */
export function weightLabel(units: UnitSystem, t: TFunction): string {
  return `${t('gearPages.form.weight')} (${weightUnit(units)})`
}
