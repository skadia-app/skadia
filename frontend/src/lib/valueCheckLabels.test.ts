import { describe, expect, it } from 'vitest'

import { resources } from '@/i18n/resources'
import {
  demReasonKey,
  fileOriginKey,
  metricKey,
  qualityReasonKey,
  reasonKey,
  sourceKey,
  transitionFailureKey,
} from './valueCheckLabels'

const LOCALES = ['de', 'en', 'fr', 'it', 'es'] as const

function exists(locale: (typeof LOCALES)[number], key: string): boolean {
  const value = key.split('.').reduce<unknown>((node, part) => {
    if (!node || typeof node !== 'object') return undefined
    return (node as Record<string, unknown>)[part]
  }, resources[locale])
  return typeof value === 'string' && value.length > 0
}

function expectInAllLocales(key: string) {
  for (const locale of LOCALES) expect(exists(locale, key), `${locale}: ${key}`).toBe(true)
}

const REASONS = [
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
]
const QUALITY_REASONS = [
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
]
const TRANSITION_FAILURES = [
  'capability_unavailable',
  'no_gps',
  'coverage_partial',
  'source_unavailable',
  'not_applicable',
  'no_original_file',
  'parse_failed',
  'unsupported',
  'split_invalid',
]
const DEM_REASONS = [
  'capability_unavailable',
  'not_checked',
  'no_gps',
  'no_original_file',
  'coverage_partial',
  'coverage_none',
]
const FILE_ORIGINS = ['device_session', 'parser_derived', 'stream_min', 'platform', 'edited', 'unknown']

describe('value check labels', () => {
  it('maps every known code to a key present in all five locales', () => {
    for (const c of REASONS) expectInAllLocales(reasonKey(c))
    for (const c of ['elev_gain_differs', 'elev_loss_differs']) {
      const key = reasonKey(c, { band_upper_value: 10 })
      expect(key).toBe(`valueCheck.reason.${c}Band`)
      expectInAllLocales(key)
    }
    for (const c of QUALITY_REASONS) expectInAllLocales(qualityReasonKey(c))
    for (const c of TRANSITION_FAILURES) expectInAllLocales(transitionFailureKey(c))
    for (const c of DEM_REASONS) expectInAllLocales(demReasonKey(c))
    for (const c of FILE_ORIGINS) expectInAllLocales(fileOriginKey(c))
    for (const m of ['distance', 'elevation', 'moving_time'] as const) expectInAllLocales(metricKey(m))
  })

  it('maps every known code to its own key, not the fallback', () => {
    for (const c of REASONS) expect(reasonKey(c)).toBe(`valueCheck.reason.${c}`)
    for (const c of QUALITY_REASONS) expect(qualityReasonKey(c)).toBe(`valueCheck.qualityReason.${c}`)
    for (const c of TRANSITION_FAILURES) expect(transitionFailureKey(c)).toBe(`valueCheck.transitionFailure.${c}`)
    for (const c of DEM_REASONS) expect(demReasonKey(c)).toBe(`valueCheck.demReason.${c}`)
  })

  it('falls back to the unknownCode keys for unknown or missing codes', () => {
    expect(reasonKey('private_backend_code')).toBe('valueCheck.reason.unknownCode')
    expect(reasonKey(null)).toBe('valueCheck.reason.unknownCode')
    expect(qualityReasonKey('x')).toBe('valueCheck.qualityReason.unknownCode')
    expect(transitionFailureKey('x')).toBe('valueCheck.transitionFailure.unknownCode')
    expect(demReasonKey('x')).toBe('valueCheck.demReason.unknownCode')
    expect(fileOriginKey(null)).toBe('valueCheck.fileOrigin.unknown')
    expect(fileOriginKey('x')).toBe('valueCheck.fileOrigin.unknown')
    for (const key of [
      'valueCheck.reason.unknownCode',
      'valueCheck.qualityReason.unknownCode',
      'valueCheck.transitionFailure.unknownCode',
      'valueCheck.demReason.unknownCode',
      'valueCheck.source.unknownCode',
    ]) {
      expectInAllLocales(key)
    }
  })

  it('does not pick the band variant for other rules or without the parameter', () => {
    expect(reasonKey('elev_gain_differs', { file_value: 1 })).toBe('valueCheck.reason.elev_gain_differs')
    expect(reasonKey('dist_differs', { band_upper_value: 1 })).toBe('valueCheck.reason.dist_differs')
  })

  it('picks the source label by metric, source and file origin', () => {
    expect(sourceKey('distance', 'file', 'parser_derived')).toBe('valueCheck.source.file')
    expect(sourceKey('distance', 'file', 'device_session')).toBe('valueCheck.source.fileDevice')
    expect(sourceKey('distance', 'file', null)).toBe('valueCheck.source.fileUnknown')
    expect(sourceKey('distance', 'gps', null)).toBe('valueCheck.source.gps')
    expect(sourceKey('elevation', 'recording', 'edited')).toBe('valueCheck.source.recordingElevation')
    expect(sourceKey('moving_time', 'recording', 'edited')).toBe('valueCheck.source.recordingMovingTime')
    expect(sourceKey('distance', 'recording', null)).toBe('valueCheck.source.unknownCode')
    expect(sourceKey('distance', 'group', null)).toBe('valueCheck.source.group')
    expect(sourceKey('elevation', 'dem', null)).toBe('valueCheck.source.dem')
    for (const key of [
      'file',
      'fileDevice',
      'fileUnknown',
      'gps',
      'recordingElevation',
      'recordingMovingTime',
      'group',
      'dem',
    ]) {
      expectInAllLocales(`valueCheck.source.${key}`)
    }
  })
})
