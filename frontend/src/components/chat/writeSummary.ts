import type { TFunction } from 'i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateMedium } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'
import { TRIGGER_LABEL_KEYS } from '../rule-editor/catalog'

export type WriteSummaryParams = Record<string, string | number>

const triggerName = (t: TFunction, trigger: string): string =>
  Object.hasOwn(TRIGGER_LABEL_KEYS, trigger)
    ? t(TRIGGER_LABEL_KEYS[trigger as keyof typeof TRIGGER_LABEL_KEYS])
    : trigger

/** Names a list of changed fields. Fields without a name of their own stay as they are. */
const fieldNames = (t: TFunction, i18n: { exists: (key: string) => boolean }, fields: string): string =>
  fields
    .split(', ')
    .map(field => {
      const key = `chatPage.confirm.summaryValues.fields.${field}`
      return i18n.exists(key) ? t(key) : field
    })
    .join(', ')

// Parameters whose raw backend code is translated before interpolation,
// via chatPage.confirm.summaryValues.<param>.<value>.
const ENUM_PARAMS = ['action', 'kind', 'zone', 'status', 'metric'] as const

/** A text may have a line break of its own. One in a name must not look like it. */
const inOneLine = (params: WriteSummaryParams): WriteSummaryParams =>
  Object.fromEntries(
    Object.entries(params).map(([name, value]) => [
      name,
      typeof value === 'string' ? value.replace(/\s+/g, ' ') : value,
    ]),
  )

/**
 * Renders a write-tool confirmation summary through
 * `chatPage.confirm.tools.<tool>.summary`. Falls back to `fallback` (the
 * backend's English text) when params are missing or the tool has no entry.
 */
export function renderWriteSummary(
  t: TFunction,
  i18n: { exists: (key: string) => boolean; language?: string },
  tool: string,
  params: WriteSummaryParams | undefined,
  fallback: string,
): string {
  if (!params) return fallback
  const key = `chatPage.confirm.tools.${tool}.summary`
  if (!i18n.exists(key)) return fallback

  const resolved = localizeActivity(t, inOneLine(params), i18n.language)
  for (const param of ENUM_PARAMS) {
    const raw = resolved[param]
    if (typeof raw !== 'string') continue
    const valueKey = `chatPage.confirm.summaryValues.${param}.${raw}`
    if (i18n.exists(valueKey)) resolved[param] = t(valueKey)
  }
  if (typeof resolved.trigger === 'string') resolved.trigger = triggerName(t, resolved.trigger)
  if (typeof resolved.fields === 'string') resolved.fields = fieldNames(t, i18n, resolved.fields)
  if (tool === 'record_gear_service_event' && resolved.description === '') {
    resolved.description = t('chatPage.confirm.summaryValues.description.empty')
  }
  if (tool === 'tag_activity' || tool === 'bulk_tag_activities') {
    return renderTagAssignment(t, key, resolved, params.action)
  }
  // Earlier cards have only the original impact fields. Keep their wording.
  if (tool === 'delete_tag' && typeof resolved.direct_assignments !== 'number') {
    return renderLegacyTagDeletion(t, i18n, resolved, fallback)
  }
  if (tool === 'merge_tags') return renderTagMerge(t, i18n, resolved, fallback)
  return t(key, resolved)
}

function localizeActivity(t: TFunction, params: WriteSummaryParams, language?: string): WriteSummaryParams {
  const resolved: WriteSummaryParams = { ...params }
  if (typeof params.activity_sport === 'string' && typeof params.activity_date === 'string') {
    // The server already resolved the calendar day at the start of the activity.
    resolved.activity = t('chatPage.confirm.summaryValues.untitledActivity', {
      sport: sportLabel(params.activity_sport, null, { language: supportedLanguageFrom(language) }),
      date: fmtDateMedium(params.activity_date, 'UTC', language),
    })
  }
  return resolved
}

function renderTagAssignment(t: TFunction, key: string, resolved: WriteSummaryParams, action: string | number): string {
  if (typeof resolved.affected !== 'number') return t(key, resolved)
  // One recording always means one planned change, so its card needs no counts.
  const single = typeof resolved.activity === 'string'
  const summary = single ? `${t(key, resolved)}.` : t(`${key}WithCounts`, resolved)
  if (action !== 'add') return summary
  return [summary, t('chatPage.confirm.preview.tagLocation.assignmentWeather')].join(' ')
}

function renderTagMerge(
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
  resolved: WriteSummaryParams,
  fallback: string,
): string {
  if (typeof resolved.zone_effect !== 'string') return renderLegacyTagMerge(t, i18n, resolved)
  const zoneKey = `chatPage.confirm.tools.merge_tags.zoneEffect.${resolved.zone_effect}`
  const impactKey = 'chatPage.confirm.tools.merge_tags.summaryWithImpact'
  if (!i18n.exists(zoneKey) || !i18n.exists(impactKey)) return fallback
  return t(impactKey, { ...resolved, zone_effect: t(zoneKey) })
}

function renderLegacyTagDeletion(
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
  resolved: WriteSummaryParams,
  fallback: string,
): string {
  const withRulesKey = 'chatPage.confirm.tools.delete_tag.summaryWithRules'
  if (typeof resolved.rules === 'number' && resolved.rules > 0 && i18n.exists(withRulesKey)) {
    return t(withRulesKey, { ...resolved, count: resolved.rules })
  }
  const legacy = 'chatPage.confirm.tools.delete_tag.summaryLegacy'
  return i18n.exists(legacy) ? t(legacy, resolved) : fallback
}

function renderLegacyTagMerge(
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
  resolved: WriteSummaryParams,
): string {
  const { rules, discarded_assignments: discarded } = resolved
  const hasRules = typeof rules === 'number' && Number.isFinite(rules)
  const hasDiscarded = typeof discarded === 'number' && Number.isFinite(discarded) && discarded > 0
  if (hasRules) {
    resolved.rulesText =
      rules === 0
        ? t('chatPage.confirm.summaryValues.mergeRules_zero')
        : t('chatPage.confirm.summaryValues.mergeRules', { count: rules })
  }
  if (hasDiscarded) {
    resolved.discardedText = t('chatPage.confirm.summaryValues.mergeDiscarded', { count: discarded })
  }
  const key = 'chatPage.confirm.tools.merge_tags.summary'
  if (hasRules && hasDiscarded && i18n.exists(`${key}WithRulesAndDiscarded`)) {
    return t(`${key}WithRulesAndDiscarded`, resolved)
  }
  if (hasRules && i18n.exists(`${key}WithRules`)) return t(`${key}WithRules`, resolved)
  if (hasDiscarded && i18n.exists(`${key}WithDiscarded`)) return t(`${key}WithDiscarded`, resolved)
  return t(key, resolved)
}
