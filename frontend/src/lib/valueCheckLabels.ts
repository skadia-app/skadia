import type { ValueMetricName, ValueSource } from '@/api/valueCheck'

// Pure code -> i18n key mapping. Unknown codes fall back to a `unknownCode`
// key so a backend code is never shown raw (same pattern as lib/jobLabels.ts).

const ROOT = 'valueCheck'

const METRIC_KEYS: Record<ValueMetricName, string> = {
  distance: 'distance',
  elevation: 'elevation',
  moving_time: 'movingTime',
}

const REASON_CODES: ReadonlySet<string> = new Set([
  'dist_lower_bound',
  'dist_frozen',
  'elev_gain',
  'elev_loss',
  'moving_exceeds_elapsed',
  'moving_below_recording',
  'dist_differs',
  'dist_group_evidence',
  'elev_gain_differs',
  'elev_loss_differs',
  'elev_group_evidence',
  'moving_differs',
  'source_unavailable',
  'dem_unavailable',
  'migrated',
])

// Soft elevation rules carry band_upper_value only when the band has an upper edge.
const BAND_REASON_CODES: ReadonlySet<string> = new Set(['elev_gain_differs', 'elev_loss_differs'])

const QUALITY_REASON_CODES: ReadonlySet<string> = new Set([
  'no_gps',
  'gps_coverage_low',
  'large_gaps',
  'gps_rejected_high',
  'gps_bridged',
  'gps_misses_movement',
  'stationary_heavy',
  'altitude_gps_only',
  'altitude_source_unknown',
  'altitude_steps',
  'altitude_start_drift',
  'altitude_ambiguous',
  'altitude_coverage_low',
  'altitude_group_conflict',
  'window_mismatch',
  'moving_time_device_speed',
])

const TRANSITION_FAILURE_CODES: ReadonlySet<string> = new Set([
  'capability_unavailable',
  'no_gps',
  'coverage_partial',
  'source_unavailable',
  'not_applicable',
  'no_original_file',
  'parse_failed',
  'unsupported',
  'split_invalid',
])

const DEM_REASON_CODES: ReadonlySet<string> = new Set([
  'capability_unavailable',
  'not_checked',
  'no_gps',
  'no_original_file',
  'coverage_partial',
  'coverage_none',
])

const FILE_ORIGINS: ReadonlySet<string> = new Set([
  'device_session',
  'parser_derived',
  'stream_min',
  'platform',
  'edited',
  'unknown',
])

function lookup(group: string, codes: ReadonlySet<string>, code: string | null | undefined): string {
  return codes.has(code ?? '') ? `${ROOT}.${group}.${code}` : `${ROOT}.${group}.unknownCode`
}

export function metricKey(metric: ValueMetricName): string {
  return `${ROOT}.metric.${METRIC_KEYS[metric]}`
}

/** Key of a rule or fallback reason; pass `reason_params` to pick the band variant. */
export function reasonKey(code: string | null | undefined, params?: Record<string, number>): string {
  if (code && BAND_REASON_CODES.has(code) && params?.band_upper_value !== undefined) {
    return `${ROOT}.reason.${code}Band`
  }
  return lookup('reason', REASON_CODES, code)
}

export function qualityReasonKey(code: string): string {
  return lookup('qualityReason', QUALITY_REASON_CODES, code)
}

export function transitionFailureKey(code: string | null | undefined): string {
  return lookup('transitionFailure', TRANSITION_FAILURE_CODES, code)
}

export function demReasonKey(code: string | null | undefined): string {
  return lookup('demReason', DEM_REASON_CODES, code)
}

export function fileOriginKey(origin: string | null | undefined): string {
  return `${ROOT}.fileOrigin.${FILE_ORIGINS.has(origin ?? '') ? origin : 'unknown'}`
}

/**
 * Label of a source. Pass `fileOrigin` null when the imported value is unknown
 * (`file_value` or `file_origin` null): the file source then reads "unknown".
 */
export function sourceKey(metric: ValueMetricName, source: ValueSource, fileOrigin: string | null): string {
  switch (source) {
    case 'file':
      if (fileOrigin === null) return `${ROOT}.source.fileUnknown`
      return fileOrigin === 'device_session' ? `${ROOT}.source.fileDevice` : `${ROOT}.source.file`
    case 'gps':
      return `${ROOT}.source.gps`
    case 'recording':
      if (metric === 'elevation') return `${ROOT}.source.recordingElevation`
      if (metric === 'moving_time') return `${ROOT}.source.recordingMovingTime`
      return `${ROOT}.source.unknownCode`
    case 'group':
      return `${ROOT}.source.group`
    case 'dem':
      return `${ROOT}.source.dem`
    default:
      return `${ROOT}.source.unknownCode`
  }
}
