// Params of a message that a background run or job stores (`message_code`
// + `params`), prepared for its localized text.
import { i18n } from '@/i18n/i18n'
import { messageAreaName, plannedChangeRefusalText } from '@/components/geodata/geodataLabels'
import { fmtBytes } from '@/lib/format'

export interface PreparedMessageParams {
  /** Params for `t(code, params)`. */
  params: Record<string, unknown>
  /** Untranslated technical detail (e.g. an operating system error); shown apart from the text, never in it. */
  detail: string | null
}

/**
 * Message codes whose plural form follows a param other than `count`
 * (geodata.errors.areas_failed: failed of total areas;
 * geodata.errors.landmarks_failed: failures on the same routing tiles;
 * geodata.errors.offline_cells_failed: failed of total offline map cells;
 * geodata.errors.segments_not_replaced: unreadable routing segments left).
 */
export const MESSAGE_COUNT_PARAM: Readonly<Record<string, string>> = {
  'geodata.errors.areas_failed': 'failed',
  'geodata.errors.landmarks_failed': 'failures',
  'geodata.errors.offline_cells_failed': 'failed',
  'geodata.errors.segments_not_replaced': 'failed',
}

/** Message code of the progress of the offline map run; its `cell` is a tile id or `overview`. */
export const OFFLINE_PROGRESS_CODE = 'geodata.offline.progress'

/** Code of a refused planned area change; its params name the area and the refusal. */
export const PLANNED_CHANGE_REFUSED_CODE = 'geodata.errors.planned_change_refused'

/**
 * Prepares stored params for a message text: `kind_key` (an i18n key)
 * becomes the localized `kind`, `bytes` gets a readable `size`, the plural
 * param of `code` (MESSAGE_COUNT_PARAM) becomes `count`, a refused planned
 * change gets the localized area name as `label` and the text of its
 * refusal code as `reason`, and `detail` is taken out so that it never ends
 * up in the translated text. Every place that shows a stored message goes
 * through here, so a code reads the same wherever it is shown.
 */
export function prepareMessageParams(
  params: Record<string, unknown> | null | undefined,
  code?: string | null,
): PreparedMessageParams {
  const { detail, ...rest } = params ?? {}
  const out: Record<string, unknown> = { ...rest }
  const kindKey = rest.kind_key
  if (typeof kindKey === 'string' && i18n.exists(kindKey)) out.kind = i18n.t(kindKey)
  if (typeof rest.bytes === 'number') out.size = fmtBytes(rest.bytes)
  const countParam = code ? MESSAGE_COUNT_PARAM[code] : undefined
  if (countParam && typeof rest[countParam] === 'number' && typeof rest.count !== 'number') {
    out.count = rest[countParam]
  }
  if (code === OFFLINE_PROGRESS_CODE && rest.cell === 'overview') out.cell = i18n.t('geodata.offline.overviewName')
  if (code === PLANNED_CHANGE_REFUSED_CODE) {
    out.label = messageAreaName(rest)
    out.reason = plannedChangeRefusalText(rest)
  }
  return { params: out, detail: typeof detail === 'string' && detail.trim() !== '' ? detail : null }
}
