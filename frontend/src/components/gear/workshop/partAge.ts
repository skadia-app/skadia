import type { TFunction } from 'i18next'
import type { WorkshopAge } from '@/api/workshop'
import { workshopDay, formatLocalDay } from './dates'

const isoDay = /^(\d{4})-(\d{2})-(\d{2})$/

/** Whole years, months and days from one local date to another, or undefined for invalid or future dates. */
export function ageBetween(since: string, today: string) {
  const a = isoDay.exec(since)
  const b = isoDay.exec(today)
  if (!a || !b || since > today) return undefined
  const [ay, am, ad] = [Number(a[1]), Number(a[2]), Number(a[3])]
  const [by, bm, bd] = [Number(b[1]), Number(b[2]), Number(b[3])]
  let total = (by - ay) * 12 + (bm - am)
  if (bd < ad) total -= 1
  // The day the whole months end on; a day missing in a short month becomes its last day.
  const month = am - 1 + total
  const last = new Date(Date.UTC(ay, month + 1, 0)).getUTCDate()
  const anchor = Date.UTC(ay, month, Math.min(ad, last))
  const days = Math.round((Date.UTC(by, bm - 1, bd) - anchor) / 86_400_000)
  const years = Math.floor(total / 12)
  const months = total % 12
  return { years, months, days }
}

/**
 * The time since a local date: "1 year 3 months", "4 months" or "12 days";
 * with `ago`, the phrase for a past moment ("4 months ago", "today"), whose
 * nouns some languages inflect. Undefined for invalid or future dates.
 */
export function formatAgeSince(since: string, zone: string, t: TFunction, { ago = false, now = new Date() } = {}) {
  const span = ageBetween(since, workshopDay(zone || 'UTC', now))
  if (!span) return undefined
  const { years, months, days } = span
  const unit = (name: 'years' | 'months' | 'days', count: number) =>
    t(ago ? `workshop.parts.age.ago.${name}` : `workshop.parts.age.${name}`, { count })
  if (ago && !years && !months && !days) return t('workshop.parts.age.ago.today')
  let age: string
  if (!years && !months) age = unit('days', days)
  else if (years && months)
    age = t('workshop.parts.age.yearsMonths', { years: unit('years', years), months: unit('months', months) })
  else age = years ? unit('years', years) : unit('months', months)
  return ago ? t('workshop.parts.age.ago.phrase', { age }) : age
}

/** A part's age, such as "1 year 3 months"; undefined without a valid age. */
export function formatPartAge(age: WorkshopAge, zone: string, t: TFunction, now = new Date()) {
  return formatAgeSince(age.since, zone, t, { now })
}

/** "Bought on 3 May 2025" or "First mounted on 3 May 2025". */
export function partAgeBasis(age: WorkshopAge, locale: string, t: TFunction) {
  const date = formatLocalDay(age.since, locale)
  if (!date) return undefined
  return t(age.basis === 'purchase' ? 'workshop.parts.age.purchase' : 'workshop.parts.age.firstMount', { date })
}

/**
 * "Bought 4 months ago" for something whose age counts from its purchase,
 * such as a bottle of sealant in stock; undefined otherwise.
 */
export function purchaseAge(age: WorkshopAge | undefined, zone: string, t: TFunction, now = new Date()) {
  if (age?.basis !== 'purchase') return undefined
  const ago = formatAgeSince(age.since, zone, t, { ago: true, now })
  return ago && t('workshop.parts.age.bought', { ago })
}
