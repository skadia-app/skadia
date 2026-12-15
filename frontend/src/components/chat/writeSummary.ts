import type { TFunction } from 'i18next'

export type WriteSummaryParams = Record<string, string | number>

// Parameters whose raw backend code is translated before interpolation,
// via chatPage.confirm.summaryValues.<param>.<value>.
const ENUM_PARAMS = ['action', 'kind', 'zone', 'status', 'metric'] as const

/**
 * Renders a write-tool confirmation summary through
 * `chatPage.confirm.tools.<tool>.summary`. Falls back to `fallback` (the
 * backend's English text) when params are missing or the tool has no entry.
 */
export function renderWriteSummary(
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
  tool: string,
  params: WriteSummaryParams | undefined,
  fallback: string,
): string {
  if (!params) return fallback
  const key = `chatPage.confirm.tools.${tool}.summary`
  if (!i18n.exists(key)) return fallback

  const resolved: WriteSummaryParams = { ...params }
  for (const param of ENUM_PARAMS) {
    const raw = resolved[param]
    if (typeof raw !== 'string') continue
    const valueKey = `chatPage.confirm.summaryValues.${param}.${raw}`
    if (i18n.exists(valueKey)) resolved[param] = t(valueKey)
  }
  if (tool === 'record_gear_service_event' && resolved.description === '') {
    resolved.description = t('chatPage.confirm.summaryValues.description.empty')
  }
  if (tool === 'delete_tag' && typeof resolved.rules === 'number' && resolved.rules > 0) {
    const withRulesKey = 'chatPage.confirm.tools.delete_tag.summaryWithRules'
    if (i18n.exists(withRulesKey)) {
      return t(withRulesKey, { ...resolved, count: resolved.rules })
    }
  }
  if (tool === 'merge_tags') {
    const hasRules = typeof resolved.rules === 'number' && Number.isFinite(resolved.rules)
    const hasDiscarded =
      typeof resolved.discarded_assignments === 'number' &&
      Number.isFinite(resolved.discarded_assignments) &&
      resolved.discarded_assignments > 0
    if (hasRules) {
      resolved.rulesText =
        resolved.rules === 0
          ? t('chatPage.confirm.summaryValues.mergeRules_zero')
          : t('chatPage.confirm.summaryValues.mergeRules', { count: resolved.rules as number })
    }
    if (hasDiscarded) {
      resolved.discardedText = t('chatPage.confirm.summaryValues.mergeDiscarded', {
        count: resolved.discarded_assignments as number,
      })
    }
    if (hasRules && hasDiscarded && i18n.exists('chatPage.confirm.tools.merge_tags.summaryWithRulesAndDiscarded')) {
      return t('chatPage.confirm.tools.merge_tags.summaryWithRulesAndDiscarded', resolved)
    }
    if (hasRules && i18n.exists('chatPage.confirm.tools.merge_tags.summaryWithRules')) {
      return t('chatPage.confirm.tools.merge_tags.summaryWithRules', resolved)
    }
    if (hasDiscarded && i18n.exists('chatPage.confirm.tools.merge_tags.summaryWithDiscarded')) {
      return t('chatPage.confirm.tools.merge_tags.summaryWithDiscarded', resolved)
    }
  }
  return t(key, resolved)
}
