import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import type { FusionMergeResponse } from '@/api/fusion'
import { workshopWriteProblem } from '@/api/workshopGuard'

const WARNING_CODES = new Set([
  'title_missing',
  'title_not_copied',
  'gear_missing',
  'gear_not_copied',
  'gear_unavailable',
  'tags_incomplete',
  'values_not_updated',
  'details_incomplete',
  'elevation_approximate',
  'lifts_may_return',
  'file_details_incomplete',
  'file_details_missing',
  'file_not_attached',
])

const FAILURE_CODES = new Set([
  'fusion_busy',
  'fusion_group_required',
  'fusion_source_missing',
  'fusion_source_not_member',
  'fusion_already_merged',
  'fusion_source_is_leg',
  'split_in_progress',
])

/** What a completed fusion did not take over as chosen, each reason once. */
export function fusionWarningTexts(result: FusionMergeResponse, t: TFunction): string[] {
  // A server that sends no codes only has English texts, so its warnings share one general text.
  const codes = result.warning_details?.map(warning => warning.code) ?? result.warnings?.map(() => 'other') ?? []
  return [
    ...new Set(codes.map(code => t(`workshopOperations.fusion.warnings.${WARNING_CODES.has(code) ? code : 'other'}`))),
  ]
}

// The group's recordings are no longer as the page shows them.
const OUTDATED_SOURCES_CODES = new Set(['fusion_already_merged', 'fusion_source_missing', 'fusion_source_not_member'])

function failureCode(error: unknown): string {
  const code = error instanceof ApiError ? error.json?.code : undefined
  return typeof code === 'string' ? code : ''
}

/** Whether a refused fusion shows that the sources must be loaded again. */
export function fusionSourcesOutdated(error: unknown): boolean {
  return OUTDATED_SOURCES_CODES.has(failureCode(error))
}

/** Why a fusion failed and what helps. */
export function fusionFailureText(error: unknown, t: TFunction): string {
  if (workshopWriteProblem(error)?.kind === 'busy') return t('workshop.problems.busy')
  const code = failureCode(error)
  return t(`workshopOperations.fusion.failures.${FAILURE_CODES.has(code) ? code : 'other'}`)
}
