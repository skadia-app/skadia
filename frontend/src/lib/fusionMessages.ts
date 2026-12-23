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
  'tags_outdated',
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
  'fusion_sources_changed',
  'fusion_source_missing',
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

/** Why a fusion failed and what helps. */
export function fusionFailureText(error: unknown, t: TFunction): string {
  if (workshopWriteProblem(error)?.kind === 'busy') return t('workshop.problems.busy')
  const code = error instanceof ApiError ? error.json?.code : undefined
  return t(`workshopOperations.fusion.failures.${typeof code === 'string' && FAILURE_CODES.has(code) ? code : 'other'}`)
}
