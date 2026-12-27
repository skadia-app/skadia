import type { RecordingGroup, RecordingGroupMember } from '@/api/types'

export function recordingMember(index: number): RecordingGroupMember {
  return {
    activity_id: `activity-${index}`,
    is_fused: false,
    fusion_source_count: 0,
    is_primary: index === 1,
    title: null,
    title_auto: null,
    started_at: '2026-05-18T08:00:00Z',
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 1000,
    elapsed_time_s: 600,
    field_richness: 0,
    source_device: `Device ${index}`,
    source: 'upload',
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: 10,
    elevation_loss_m: 10,
  }
}

export function recordingGroup(count: number): RecordingGroup {
  return {
    id: 'group-1',
    user_id: 'user-1',
    primary_activity_id: 'activity-1',
    primary_choice: 'auto',
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    created_at: '2026-05-18T08:00:00Z',
    confirmed: false,
    members: Array.from({ length: count }, (_, i) => recordingMember(i + 1)),
  }
}
