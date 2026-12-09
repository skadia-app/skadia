// Params of a message that a background run or job stores (`message_code`
// + `params`), prepared for its localized text.
import { i18n } from '@/i18n/i18n'
import { formatBytes } from '@/components/geodata/geodataLabels'

export interface PreparedMessageParams {
  /** Params for `t(code, params)`. */
  params: Record<string, unknown>
  /** Untranslated technical detail (e.g. an operating system error); shown apart from the text, never in it. */
  detail: string | null
}

/**
 * Message codes whose plural form follows a param other than `count`
 * (geodata.errors.areas_failed: failed of total areas;
 * geodata.errors.landmarks_failed: failures on the same routing tiles).
 */
export const MESSAGE_COUNT_PARAM: Readonly<Record<string, string>> = {
  'geodata.errors.areas_failed': 'failed',
  'geodata.errors.landmarks_failed': 'failures',
}

/**
 * Prepares stored params for a message text: `kind_key` (an i18n key)
 * becomes the localized `kind`, `bytes` gets a readable `size`, the plural
 * param of `code` (MESSAGE_COUNT_PARAM) becomes `count`, and `detail` is
 * taken out so that it never ends up in the translated text. Every place
 * that shows a stored message goes through here, so a code reads the same
 * wherever it is shown.
 */
export function prepareMessageParams(
  params: Record<string, unknown> | null | undefined,
  code?: string | null,
): PreparedMessageParams {
  const { detail, ...rest } = params ?? {}
  const out: Record<string, unknown> = { ...rest }
  const kindKey = rest.kind_key
  if (typeof kindKey === 'string' && i18n.exists(kindKey)) out.kind = i18n.t(kindKey)
  if (typeof rest.bytes === 'number') out.size = formatBytes(rest.bytes)
  const countParam = code ? MESSAGE_COUNT_PARAM[code] : undefined
  if (countParam && typeof rest[countParam] === 'number' && typeof rest.count !== 'number') {
    out.count = rest[countParam]
  }
  return { params: out, detail: typeof detail === 'string' && detail.trim() !== '' ? detail : null }
}
