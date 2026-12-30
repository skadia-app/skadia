import { i18n } from '@/i18n/i18n'
import { fmtNumber } from '@/lib/format'
import {
  GEO_BBOX_API_ERRORS,
  GEO_OFFLINE_DETAIL_DEFAULT,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  type GeoArea,
  type GeoBBox,
  type GeoFeature,
} from '@/api/geodata'
import { BBOX_MAX_LAT, BBOX_MAX_LON, BBOX_MIN_SIDE_DEG, bboxAreaSqDeg, clampBBox, validateBBox } from './BBoxPicker'
import { geodataApiErrorText } from './geodataLabels'

/** Detail level to send for an area: with the feature when it is added, else only when it changes. */
export function offlineDetailChange(
  area: GeoArea,
  features: readonly GeoFeature[],
  detail: number,
): number | undefined {
  if (!features.includes('offline_map')) return undefined
  const changed = detail !== (area.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT)
  return !area.features.includes('offline_map') || changed ? detail : undefined
}

/**
 * Text of an error of the geodata admin API; a refused rectangle names the
 * broken rule with the picker's texts.
 */
export function rectangleAwareErrorText(err: unknown, bbox: GeoBBox | null, locale: string): string {
  if (geodataApiErrorCode(err) !== GEO_BBOX_API_ERRORS.bboxInvalid) return geodataApiErrorText(err)
  const details = geodataApiErrorDetails(err) ?? {}
  const fmt = (n: number, digits = 2) => fmtNumber(n, { maximumFractionDigits: digits }, locale)
  const max = typeof details.max_sq_deg === 'number' ? details.max_sq_deg : null
  switch (details.rule) {
    case 'range':
      return i18n.t('geodata.bboxPicker.errors.range', { lon: fmt(BBOX_MAX_LON), lat: fmt(BBOX_MAX_LAT) })
    case 'side':
      return i18n.t('geodata.bboxPicker.errors.side', { min: fmt(BBOX_MIN_SIDE_DEG) })
    case 'area':
      if (bbox && max !== null) {
        return i18n.t('geodata.bboxPicker.errors.area', { area: fmt(bboxAreaSqDeg(bbox), 1), max: fmt(max, 1) })
      }
      break
    default:
      break
  }
  return geodataApiErrorText(err)
}

/**
 * A rectangle the add dialog can open with: as it is when it keeps the
 * rules, else shrunk around its centre to the largest allowed size
 * (`clamped`). Null when no valid rectangle results.
 */
export function fitPrefillRectangle(b: GeoBBox, maxSqDeg: number): { bbox: GeoBBox; clamped: boolean } | null {
  if (validateBBox(b, maxSqDeg) === null) return { bbox: b, clamped: false }
  const clamped = clampBBox(b, maxSqDeg)
  if (!clamped || validateBBox(clamped, maxSqDeg) !== null) return null
  return { bbox: clamped, clamped: true }
}

export function sameSet(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every(x => b.includes(x))
}
