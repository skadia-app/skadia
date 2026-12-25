// Texts of area requests: how a request names its region, status labels,
// error texts and the notifications about requests.
import { i18n } from '@/i18n/i18n'
import {
  GEO_REQUEST_API_ERRORS,
  GEO_REQUEST_NOTE_MAX,
  type GeoAreaRequest,
  type GeoBBox,
  geodataApiErrorCode,
  geodataApiErrorDetails,
} from '@/api/geodata'
import { featureList, geodataApiErrorText, regionName } from './geodataLabels'
import { fmtNumber } from '@/lib/format'

/** What names the region of a request: the catalogue entry, or none for a rectangle. */
type RequestSubject = Pick<GeoAreaRequest, 'kind' | 'region_id' | 'iso'> & { label: string }

/** Name of the requested region in the UI language; "Ausschnitt" for a rectangle. */
export function requestSubjectName(subject: RequestSubject): string {
  if (subject.kind === 'catalog' && subject.region_id) {
    return regionName({ id: subject.region_id, iso: subject.iso, label: subject.label })
  }
  return i18n.t('geodata.requests.rectangle')
}

/** Name of a request's region, from the fields of the request view. */
export function areaRequestName(request: Pick<GeoAreaRequest, 'kind' | 'region_id' | 'iso' | 'region_label'>): string {
  return requestSubjectName({ ...request, label: request.region_label })
}

/** A requested rectangle as text: west/south to east/north in degrees. */
export function requestBBoxText(bbox: GeoBBox): string {
  const fmt = (value: number) => fmtNumber(value, { maximumFractionDigits: 3 })
  return i18n.t('geodata.requests.bboxText', {
    minLon: fmt(bbox.min_lon),
    minLat: fmt(bbox.min_lat),
    maxLon: fmt(bbox.max_lon),
    maxLat: fmt(bbox.max_lat),
  })
}

/** Localized status of a request. */
export function requestStatusLabel(status: string): string {
  const key = `geodata.requests.status.${status}`
  return i18n.exists(key) ? i18n.t(key) : status
}

/**
 * Text of an error of the request API; the limit text names the user's
 * limit. Errors of the area add (functions, region) use the area texts.
 */
export function areaRequestErrorText(err: unknown, maxPending: number): string {
  const code = geodataApiErrorCode(err)
  switch (code) {
    case GEO_REQUEST_API_ERRORS.limit:
      return i18n.t('geodata.requests.errors.limit', { max: maxPending })
    case GEO_REQUEST_API_ERRORS.rate:
      return i18n.t('geodata.requests.errors.rate')
    case GEO_REQUEST_API_ERRORS.duplicate:
      return i18n.t('geodata.requests.errors.duplicate')
    case GEO_REQUEST_API_ERRORS.featuresAvailable: {
      const features = geodataApiErrorDetails(err)?.features
      return i18n.t('geodata.requests.errors.featuresAvailable', {
        features: featureList(Array.isArray(features) ? features.filter(f => typeof f === 'string') : []),
      })
    }
    case GEO_REQUEST_API_ERRORS.disabled:
      return i18n.t('geodata.requests.errors.disabled')
    case GEO_REQUEST_API_ERRORS.notFound:
      return i18n.t('geodata.requests.errors.notFound')
    case GEO_REQUEST_API_ERRORS.notPending:
      return i18n.t('geodata.requests.errors.notPending')
    case GEO_REQUEST_API_ERRORS.areaNotFound:
      return i18n.t('geodata.requests.errors.areaNotFound')
    case GEO_REQUEST_API_ERRORS.noteTooLong: {
      const max = geodataApiErrorDetails(err)?.max
      return i18n.t('geodata.requests.errors.noteTooLong', {
        max: typeof max === 'number' ? max : GEO_REQUEST_NOTE_MAX,
      })
    }
    default:
      return geodataApiErrorText(err)
  }
}
