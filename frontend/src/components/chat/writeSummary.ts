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
  return t(key, resolved)
}
