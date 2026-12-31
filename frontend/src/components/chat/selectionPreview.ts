import type { TFunction } from 'i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateMedium } from '@/lib/format'
import { isRecord } from '@/lib/isRecord'
import { countryNameFormatter, placeSearchLocale } from '@/lib/placeSearchArea'
import { sportDetailLabel } from '@/lib/sportTaxonomy'

const KEY = 'chatPage.confirm.preview.criteria'

const LABEL_KEYS: Record<string, string> = {
  activity_id_count: `${KEY}.activityIds`,
  activity_ids: `${KEY}.activityIds`,
  all_history: `${KEY}.allHistory`,
  country_codes: `${KEY}.countries`,
  date_from: `${KEY}.from`,
  date_to: `${KEY}.to`,
  days: `${KEY}.days`,
  gear_name: 'chatPage.confirm.preview.gear',
  gear_id: `${KEY}.gearId`,
  is_commute: `${KEY}.commute`,
  is_electric: `${KEY}.electric`,
  is_indoor: `${KEY}.indoor`,
  is_virtual: `${KEY}.virtual`,
  max_distance_km: `${KEY}.maxDistance`,
  min_distance_km: `${KEY}.minDistance`,
  sport_query: `${KEY}.sport`,
  sport_type: `${KEY}.sport`,
  sub_type: `${KEY}.subType`,
  tag_name: 'chatPage.confirm.preview.tag',
  title_search: `${KEY}.title`,
}

type Criteria = Record<string, unknown>

/** The filters of an agreed selection in words, one per line. */
export function selectionLines(
  criteria: Criteria,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string[] {
  const { sub_type: subType, ...rest } = criteria
  const language = supportedLanguageFrom(locale)
  const sport = typeof rest.sport_type === 'string' ? rest.sport_type : null
  const sportLabel =
    sport === null ? '' : sportDetailLabel(sport, typeof subType === 'string' ? subType : null, language)
  // The label of the sport names a subtype it knows.
  const named = sport && typeof subType === 'string' && sportLabel !== sportDetailLabel(sport, null, language)
  return Object.entries(named ? rest : criteria).map(([key, value]) => {
    const label = LABEL_KEYS[key]
    const text = valueText(key, value, sportLabel, t, formatDistance, locale)
    return `${typeof label === 'string' ? t(label) : key}: ${text}`
  })
}

function valueText(
  key: string,
  value: unknown,
  sportLabel: string,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string {
  if (typeof value === 'boolean') return value ? t('common.yes') : t('common.no')
  if (typeof value === 'number') return key.endsWith('_distance_km') ? formatDistance(value * 1000) : String(value)
  if (Array.isArray(value)) {
    if (key === 'country_codes') {
      const countryName = countryNameFormatter(placeSearchLocale(locale))
      return value
        .map(item => {
          const code = String(item)
          return countryName(code, code)
        })
        .join(', ')
    }
    return value.map(item => String(item)).join(', ')
  }
  if (typeof value !== 'string') return isRecord(value) ? JSON.stringify(value) : '-'
  if (key === 'sport_type') return sportLabel
  if (key === 'sub_type' && !value) return t('segmentsList.leaderboard.noSubType')
  if (key === 'date_from' || key === 'date_to') return fmtDateMedium(value, 'UTC', locale)
  return value
}

/** What a recomputation covers, and whether gear usage may change with it. */
export function recomputeLines(preview: Record<string, unknown>, t: TFunction): string[] {
  const lines: string[] = []
  if (Array.isArray(preview.scope)) {
    const parts = preview.scope.map(part => {
      const key = String(part)
      if (key === 'gear_usage') return t('chatPage.confirm.preview.recompute.gearUsage')
      if (key === 'lift_stats') return t('chatPage.confirm.preview.recompute.liftStats')
      return key
    })
    lines.push(`${t('chatPage.confirm.preview.recompute.scope')}: ${parts.join(', ')}`)
  }
  if (preview.gear_usage_may_change === true) lines.push(t('chatPage.confirm.preview.recompute.gearUsageMayChange'))
  return lines
}
