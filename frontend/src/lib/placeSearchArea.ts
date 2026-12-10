import type { PlaceSearchResult } from '@/hooks/usePlaceSearch'
import { FALLBACK_LANGUAGE, isSupportedLanguage, localeForLanguage } from '@/i18n/languages'

/** Map zoom for a chosen result: addresses and streets closer than the caller's default for places. */
export function placeSearchZoom(result: PlaceSearchResult, placeZoom: number): number {
  if (result.type === 'address') return 17
  if (result.type === 'street') return 16
  return placeZoom
}

/** Locale of the interface language for country names. */
export function placeSearchLocale(language: string): string {
  const code = language.slice(0, 2)
  return localeForLanguage(isSupportedLanguage(code) ? code : FALLBACK_LANGUAGE)
}

function countryName(code: string | undefined, fallback: string | undefined, locale: string): string {
  if (code) {
    try {
      const name = new Intl.DisplayNames([locale], { type: 'region' }).of(code)
      if (name && name !== code) return name
    } catch {
      // Not a region code: use the name the server sent.
    }
  }
  return fallback ?? ''
}

/**
 * The second line of a result: where it lies, as "locality · municipality ·
 * district · state · country". A part equal to the result's name or to the
 * part before it is left out, and so is the country of the reference point.
 * A postcode goes before the first place part; a named building or point of
 * interest starts with its street address.
 */
export function placeAreaLine(
  result: PlaceSearchResult,
  referenceCountryCode: string | undefined,
  locale: string,
): string {
  const area = result.area
  if (!area) return ''
  const places = [area.locality, area.municipality, area.district, area.state]
  const sameCountry =
    !!referenceCountryCode &&
    !!area.country_code &&
    area.country_code.toUpperCase() === referenceCountryCode.toUpperCase()
  const country = sameCountry ? '' : countryName(area.country_code, area.country, locale)

  const parts: string[] = []
  // The last place part without its postcode, to drop a repeat of it.
  let previous = ''
  const name = result.name.trim().toLowerCase()
  const repeated = (value: string) => {
    const v = value.trim().toLowerCase()
    return v === name || v === previous
  }
  let postcode = area.postcode?.trim() ?? ''
  for (const place of places) {
    const value = place?.trim()
    if (!value || repeated(value)) continue
    previous = value.toLowerCase()
    if (postcode) {
      parts.push(`${postcode} ${value}`)
      postcode = ''
    } else {
      parts.push(value)
    }
  }
  if (postcode) parts.unshift(postcode)
  if (country && !repeated(country)) parts.push(country)
  const street = [area.street, area.housenumber].filter(Boolean).join(' ').trim()
  if (street && street.toLowerCase() !== result.name.trim().toLowerCase()) parts.unshift(street)
  return parts.join(' · ')
}
