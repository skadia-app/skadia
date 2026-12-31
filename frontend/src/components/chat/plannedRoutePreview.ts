import type { TFunction } from 'i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtTime } from '@/lib/format'
import { isRecord } from '@/lib/isRecord'
import { getRouteModifierLabels, type RouteModifierKey } from '@/lib/routeModifierLabels'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { textValue } from '@/lib/textValue'

const texts = 'chatPage.confirm.preview'

function pointText(point: Record<string, unknown>): string {
  const name = textValue(point.name)
  if (name) return name
  return typeof point.lat === 'number' && typeof point.lng === 'number'
    ? `${point.lat.toFixed(4)}, ${point.lng.toFixed(4)}`
    : ''
}

/** The route that will be saved, as the server calculated it, with the label shown in the chat. */
export function formatPlannedRoutePreview(
  preview: Record<string, unknown>,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string {
  const lines: string[] = []
  const add = (label: string, value: string | undefined) => value && lines.push(`${label}: ${value}`)
  add(t(`${texts}.plannedRoute.label`), textValue(preview.route_label))
  add(t(`${texts}.name`), textValue(preview.name))
  // Indented, so that a line of it does not look like a fact about the route.
  add(
    t('routePlanner.metadata.description'),
    textValue(preview.description)?.replace(/\s*[\r\n\u2028\u2029]+\s*/g, '\n  '),
  )
  const sport = textValue(preview.sport_type)
  if (sport) {
    const modifiers = Object.entries(getRouteModifierLabels())
      .filter(([key]) => preview[key as RouteModifierKey] === true)
      .map(([, label]) => label)
    const name = sportDetailLabel(sport, textValue(preview.sub_type) || null, supportedLanguageFrom(locale))
    add(t('routePlanner.metadata.sport'), [name, ...modifiers].join(' · '))
  }
  if (typeof preview.total_distance_m === 'number') {
    add(t(`${texts}.distance`), formatDistance(preview.total_distance_m))
  }
  add(t(`${texts}.profile`), textValue(preview.profile))
  const points = Array.isArray(preview.points) ? preview.points.filter(isRecord) : []
  if (points.length > 0) {
    lines.push(`${t(`${texts}.plannedRoute.waypoints`, { count: points.length })}:`)
    lines.push(...points.map((point, i) => `  ${i + 1}. ${pointText(point)}`))
  }
  const expires = textValue(preview.preview_expires_at)
  if (expires) add(t(`${texts}.plannedRoute.validUntil`), fmtTime(expires, undefined, locale))
  return lines.join('\n')
}
