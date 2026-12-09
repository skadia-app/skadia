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
 * Prepares stored params for a message text: `kind_key` (an i18n key)
 * becomes the localized `kind`, `bytes` gets a readable `size`, and
 * `detail` is taken out so that it never ends up in the translated text.
 */
export function prepareMessageParams(params: Record<string, unknown> | null | undefined): PreparedMessageParams {
  const { detail, ...rest } = params ?? {}
  const out: Record<string, unknown> = { ...rest }
  const kindKey = rest.kind_key
  if (typeof kindKey === 'string' && i18n.exists(kindKey)) out.kind = i18n.t(kindKey)
  if (typeof rest.bytes === 'number') out.size = formatBytes(rest.bytes)
  return { params: out, detail: typeof detail === 'string' && detail.trim() !== '' ? detail : null }
}
