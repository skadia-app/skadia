import type { SegmentEffort } from '@/api/segments'

export function makeSegmentEffort(id: string, elapsed: number, values: Partial<SegmentEffort> = {}): SegmentEffort {
  return {
    id,
    segment_id: `segment-${id}`,
    activity_id: `activity-${id}`,
    started_at: '2026-05-20T12:00:00Z',
    elapsed_time_s: elapsed,
    is_reverse: false,
    sport_type: 'cycling',
    is_personal_best: values.personal_rank === 1,
    is_segment_record: false,
    segment_name: `Segment ${id}`,
    segment_type: 'standard',
    course: { current: true },
    ...values,
  }
}
