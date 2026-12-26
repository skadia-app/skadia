import type { TFunction } from 'i18next'
import { formatList } from '@/lib/format'
import type { CountingArea, RuleAction } from '@/api/types'
import { COUNTING_AREAS, LEGACY_STATS_AREAS, RULE_SET_FIELD_COLUMNS } from '@/lib/ruleCatalog.generated'

export function legacyCountingAreas(field: unknown): readonly CountingArea[] | undefined {
  if (field === 'exclude_from_stats') return LEGACY_STATS_AREAS
  if (field === 'exclude_from_heatmap') return ['heatmap']
}

export const editableFieldColumns = RULE_SET_FIELD_COLUMNS.filter(field => !legacyCountingAreas(field))

// The editor, summary and confirmation must agree on both scope and polarity.
export function upgradeCountingAction(action: RuleAction): RuleAction {
  if (action.action !== 'set_field') return action
  const areas = legacyCountingAreas(action.params?.field)
  if (!areas) return action
  const excluded = action.params.value
  return { action: 'set_counting', params: { areas, counts: typeof excluded === 'boolean' ? !excluded : undefined } }
}

export function isCountingArea(value: unknown): value is CountingArea {
  return COUNTING_AREAS.some(area => area === value)
}

export function validCountingParams(
  params: Record<string, unknown> | undefined,
): params is { areas: CountingArea[]; counts: boolean } {
  const areas = params?.areas
  return (
    typeof params?.counts === 'boolean' &&
    Array.isArray(areas) &&
    areas.length > 0 &&
    areas.every(isCountingArea) &&
    new Set(areas).size === areas.length
  )
}

export function countingAreaLabels(areas: readonly CountingArea[], t: TFunction) {
  return formatList(areas.map(area => t(`counting.areas.${area}.label`)))
}
