import type { RecordingCase, RecordingCases, RecordingSide } from '@/api/importWizard'
import type { GroupOverview, RecordingPreview } from '@/api/recordingGroups'

export function recording(id: string, changes: Partial<RecordingPreview> = {}): RecordingPreview {
  return {
    id,
    title: 'Recording ' + id,
    started_at: '2026-05-31T08:00:00Z',
    sport_type: 'cycling',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    has_gps: false,
    is_primary: false,
    is_fused: false,
    fusion_source_count: 0,
    distance_m: 1609.344,
    source_device: 'Device ' + id,
    ...changes,
  }
}

export function side(group_id: string | null, ...recordings: RecordingPreview[]): RecordingSide {
  return { group_id, recordings: recordings.map((r, i) => ({ ...r, is_primary: !!group_id && i === 0 })) }
}

export function decision(left: RecordingSide, right: RecordingSide): RecordingCase {
  const kind = left.group_id ? 'merge' : right.group_id ? 'join' : 'pair'
  const pairs = left.recordings.flatMap(a =>
    right.recordings.map(b => ({ activity_id_a: a.id, activity_id_b: b.id, overlap_percent: 98.4 })),
  )
  return {
    key: [kind, left.group_id ?? left.recordings[0].id, right.group_id ?? right.recordings[0].id].join(':'),
    kind,
    blocked: false,
    blockers: [],
    sides: [left, right],
    pairs,
    possible_pairs: pairs.length,
  }
}

export const queueEntry = decision(
  side(null, recording('activity-a', { title: 'Morning Ride', elevation_gain_m: 100 })),
  side(
    null,
    recording('activity-b', { title: 'Device Track', started_at: '2026-05-31T08:01:00Z', distance_m: 804.672 }),
  ),
)

export const queueOf = (...cases: RecordingCase[]): RecordingCases => ({ cases, total: cases.length, computing: false })

export function group(id: string, ...recordings: RecordingPreview[]): GroupOverview {
  return {
    id,
    recordings,
    overlap: {
      min_percent: null,
      max_percent: null,
      compared_pairs: 0,
      possible_pairs: (recordings.length * (recordings.length - 1)) / 2,
    },
  }
}
