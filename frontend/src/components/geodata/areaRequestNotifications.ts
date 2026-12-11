// Texts of the notifications about area requests (category `geodata`).
import { i18n } from '@/i18n/i18n'
import type { GeoAreaNaming } from '@/api/geodata'
import { requestSubjectName } from './areaRequestLabels'
import { featureList, messageAreaName } from './geodataLabels'

/** Notification keys about area requests (category `geodata`). */
export const AREA_REQUEST_NOTIFICATIONS = {
  created: 'notifications.geodata.requestCreated',
  declined: 'notifications.geodata.requestDeclined',
  approved: 'notifications.geodata.requestApproved',
  areaReady: 'notifications.geodata.requestAreaReady',
} as const

const AREA_REQUEST_KEYS: ReadonlySet<string> = new Set(Object.values(AREA_REQUEST_NOTIFICATIONS))

function text(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function strings(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
}

/**
 * Title and body of an area request notification from its params
 * `{request_id, kind, region_id, iso, label, features}` plus `note`
 * (declined, approved), `area` (approved, area ready: the area an admin
 * created or linked) and `outcome` (area ready: `ok` or `failed`); null for
 * other keys.
 */
export function areaRequestNotification(
  key: string,
  params: Record<string, unknown>,
): { title: string; body: string } | null {
  if (!AREA_REQUEST_KEYS.has(key)) return null
  const name = requestSubjectName({
    kind: params.kind === 'catalog' ? 'catalog' : 'bbox',
    region_id: typeof params.region_id === 'string' ? params.region_id : null,
    iso: strings(params.iso),
    label: text(params.label),
  })
  const note = text(params.note).trim()
  const area =
    params.area && typeof params.area === 'object' ? (params.area as Record<string, unknown> & GeoAreaNaming) : null
  const areaLabel = area ? messageAreaName(area) || name : name
  switch (key) {
    case AREA_REQUEST_NOTIFICATIONS.created:
      return {
        title: i18n.t(`${key}.title`),
        body: i18n.t(`${key}.body`, { name, features: featureList(strings(params.features)) }),
      }
    case AREA_REQUEST_NOTIFICATIONS.declined:
      return {
        title: i18n.t(`${key}.title`),
        body: i18n.t(note ? `${key}.bodyNote` : `${key}.body`, { name, note }),
      }
    case AREA_REQUEST_NOTIFICATIONS.approved:
      return {
        title: i18n.t(`${key}.title`, { label: areaLabel }),
        body: i18n.t(note ? `${key}.bodyNote` : `${key}.body`, { name, note }),
      }
    default: {
      const failed = params.outcome === 'failed'
      return {
        title: i18n.t(failed ? `${key}.titleFailed` : `${key}.title`, { label: areaLabel }),
        body: i18n.t(failed ? `${key}.bodyFailed` : `${key}.body`, { label: areaLabel }),
      }
    }
  }
}
