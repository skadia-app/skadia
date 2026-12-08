import type { TFunction } from 'i18next'

export type AgentCodeParams = Record<string, string | number>

// Variant keys picked by parameter presence; the contract code stays the same.
const VARIANTS: Record<string, { param: string; suffix: string }> = {
  rate_limited: { param: 'retry_after_s', suffix: '_retry' },
  create_missing_object: { param: 'name', suffix: '_named' },
}

// Parameters whose raw value is first looked up in a catalog sub-namespace.
const PARAM_CATALOGS: Record<string, string> = {
  object: 'objects',
}

function hasValue(v: unknown): boolean {
  return v !== undefined && v !== null && v !== ''
}

/**
 * Renders a backend-provided agent code through `chatPage.codes.<code>`.
 * Falls back to `fallback` (the backend's English text) when the code is
 * missing or has no catalog entry.
 */
export function renderAgentCode(
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
  code: string | undefined,
  params: AgentCodeParams | undefined,
  fallback: string,
): string {
  if (!code) return fallback
  let key = `chatPage.codes.${code}`
  const variant = VARIANTS[code]
  if (variant && hasValue(params?.[variant.param]) && i18n.exists(key + variant.suffix)) {
    key += variant.suffix
  }
  if (!i18n.exists(key)) return fallback

  const resolved: AgentCodeParams = { ...params }
  for (const [param, catalog] of Object.entries(PARAM_CATALOGS)) {
    const raw = resolved[param]
    if (typeof raw !== 'string') continue
    const catalogKey = `chatPage.codes.${catalog}.${raw}`
    resolved[param] = i18n.exists(catalogKey) ? t(catalogKey) : raw
  }
  return t(key, resolved)
}
