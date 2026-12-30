// Which source a data field of a fusion comes from when the choice is automatic:
// for the preselection and for fields whose source can no longer be fused.

import type { RecordingGroupMember, StreamPoint } from '@/api/types'
import type { FusionActivityInfo } from '@/pages/FusionPage'
import { FUSION_FIELDS, sourceHasField } from './FusionFieldTable'

/** A source and the kinds of data it has. */
export type SourceCapabilities = Pick<
  FusionActivityInfo,
  | 'id'
  | 'has_gps'
  | 'has_hr'
  | 'has_power'
  | 'has_altitude'
  | 'has_cadence'
  | 'has_temperature'
  | 'has_running_dynamics'
>

export const PRESELECTED_FIELDS: readonly string[] = [
  FUSION_FIELDS.GPS,
  FUSION_FIELDS.HR,
  FUSION_FIELDS.POWER,
  FUSION_FIELDS.ALTITUDE,
  FUSION_FIELDS.CADENCE,
  FUSION_FIELDS.TEMPERATURE,
]

export function sourceCapabilities(
  id: string,
  member: RecordingGroupMember | undefined,
  streams: StreamPoint[] | undefined,
): SourceCapabilities {
  const points = streams ?? []
  return {
    id,
    has_gps: !!member?.has_gps || points.some(p => p.lat != null),
    has_hr: points.some(p => p.heart_rate != null),
    has_power: points.some(p => p.power_w != null && p.power_w > 0),
    has_altitude: points.some(p => p.altitude_m != null),
    has_cadence: points.some(p => p.cadence != null),
    has_temperature: points.some(p => p.temperature_c != null),
    has_running_dynamics: points.some(p => p.ground_contact_time_ms != null),
  }
}

function richness(a: SourceCapabilities): number {
  return [a.has_hr, a.has_power, a.has_altitude, a.has_cadence, a.has_temperature].filter(Boolean).length
}

/** The source with the most kinds of data, the first of equals. */
export function richestSource<T extends SourceCapabilities>(sources: T[]): T | undefined {
  return sources.reduce<T | undefined>((best, a) => (!best || richness(a) > richness(best) ? a : best), undefined)
}

/** Each field from the richest of the sources that have it; a field none of them has is left out. */
export function chooseSources(fields: readonly string[], sources: SourceCapabilities[]): Record<string, string> {
  const chosen: Record<string, string> = {}
  for (const field of fields) {
    const source = richestSource(sources.filter(a => sourceHasField(a, field)))
    if (source) chosen[field] = source.id
  }
  return chosen
}
