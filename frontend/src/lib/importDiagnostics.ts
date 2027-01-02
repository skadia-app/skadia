import type { TFunction } from 'i18next'
import { segmentCourseReason } from './segmentCourse'
import { ApiError } from '@/api/client'

// Only translate registered import diagnostics. Legacy errors and proxy replies
// may contain paths, source URLs or personal data, even in a JSON detail field.
const reasonKeys = new Map([
  ['canceled', 'canceled'],
  ['timeout', 'timeout'],
  ['file not found', 'fileNotFound'],
  ['permission denied', 'permissionDenied'],
  ['unexpected end of file', 'unexpectedEnd'],
  ['invalid JSON', 'invalidJson'],
  ['unexpected JSON format', 'unexpectedJson'],
  ['network request failed', 'networkRequest'],
  ['network error', 'network'],
  ['rate limited', 'rateLimited'],
  ['file access failed', 'fileAccess'],
  ['file too large', 'fileTooLarge'],
  ['invalid archive', 'invalidArchive'],
  ['invalid path', 'invalidPath'],
  ['invalid import date range', 'invalidDateRange'],
  ['invalid format', 'invalidFormat'],
  ['privacy zones not recognized', 'privacyZonesUnreadable'],
  ['database error', 'database'],
  ['storage quota exceeded', 'quota'],
  ['storage maintenance active', 'maintenance'],
  ['unsupported format', 'unsupportedFormat'],
  ['unsupported export language', 'unsupportedLanguage'],
  ['missing track data', 'missingTrack'],
  ['activity photo limit exceeded', 'photoLimit'],
  ['invalid timestamp format', 'timestamp'],
  ['some records failed', 'partial'],
  ['recording not trimmed', 'notTrimmed'],
  ['activity id taken', 'idTaken'],
  ['interrupted', 'interrupted'],
  ['document processing failed', 'document'],
  ['processing failed', 'failed'],
  ['upload unavailable', 'uploadUnavailable'],
  ['upload busy', 'uploadBusy'],
  ['upload stalled', 'uploadStalled'],
  ['source unavailable', 'sourceUnavailable'],
])

const skipReasonKeys = new Map([
  ['duplicate', 'alreadyPresent'],
  ['duplicate_corrected', 'alreadyPresentCorrected'],
  ['deleted', 'deleted'],
  ['recording_deleted', 'recordingDeleted'],
  ['edits_kept', 'editsKept'],
  ['shared_recording', 'sharedRecording'],
  ['date_filtered', 'dateFiltered'],
  ['date_parse_error', 'dateUnreadable'],
  ['format_unsupported', 'formatUnsupported'],
  ['not_activity_type', 'notActivity'],
  ['sport_type_error', 'sportUnknown'],
  ['limit_reached', 'limitReached'],
  ['no_geometry', 'noGeometry'],
  ['no_data', 'noData'],
  ['disabled', 'disabled'],
  ['workshop_preview_required', 'workshopReview'],
])

const problemReasons = new Map([
  ['privacy_zones_invalid', 'privacy zones not recognized'],
  ['storage_quota_exceeded', 'storage quota exceeded'],
  ['activity_photo_limit_reached', 'activity photo limit exceeded'],
  ['import_upload_unavailable', 'upload unavailable'],
  ['import_upload_busy', 'upload busy'],
  ['upload_stalled', 'upload stalled'],
  ['import_source_unavailable', 'source unavailable'],
  ['import_invalid_path', 'invalid path'],
  ['import_invalid_archive', 'invalid archive'],
  ['import_file_too_large', 'file too large'],
  ['import_unsupported_language', 'unsupported export language'],
])

export function isImportUploadBusy(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.json?.code === 'import_upload_busy'
}

/** The photo question was answered, closed or discarded in the meantime. */
export function isPhotoQuestionClosed(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.json?.code === 'photo_question_closed'
}

function courseReason(value: string) {
  const prefix = 'invalid segment course: '
  return value.startsWith(prefix) ? segmentCourseReason(value.slice(prefix.length)) : undefined
}

export function isImportReason(value: unknown): value is string {
  return typeof value === 'string' && (reasonKeys.has(value) || !!courseReason(value))
}

export function importRequestReason(error: unknown): string | undefined {
  if (error instanceof ApiError) {
    const { code, detail } = error.json ?? {}
    if (typeof code === 'string' && problemReasons.has(code)) return problemReasons.get(code)
    if (isImportReason(detail)) return detail
    if (error.status === 413) return 'file too large'
    return undefined
  }
  if (error instanceof TypeError || (error instanceof Error && error.message === 'Network error'))
    return 'network error'
  return undefined
}

/** Why a file was skipped, or undefined if the server gave no known reason. */
export function importSkipReasonLabel(reason: string | undefined, t: TFunction): string | undefined {
  const key = reason && skipReasonKeys.get(reason)
  return key ? t(`importsPage.hub.skipReasons.${key}`) : undefined
}

export function importReasonLabel(reason: string | undefined, t: TFunction): string {
  if (reason === 'processing timeout — server may have restarted') return t('importsPage.hub.errors.processingTimeout')
  const course = reason && courseReason(reason)
  if (course) return t(`segmentEditor.validation.${course}`)
  const key = reason && reasonKeys.get(reason)
  return t(`importsPage.diagnostics.${key || 'failed'}`)
}
