import type { TFunction } from 'i18next'
import type { Segment, SegmentEffort } from '@/api/segments'

export interface DirectionLabels {
  forward: string
  reverse: string
}

/** Lap courses and checkpoint courses have no meaningful direction. */
export function segmentHasDirection(segment: Pick<Segment, 'segment_type' | 'course_kind'> | undefined): boolean {
  if (!segment) return true
  return segment.segment_type !== 'lap' && segment.course_kind !== 'checkpoint_sequence'
}

/**
 * Single source of truth for direction labels on a segment:
 * - lifts: uphill ride / downhill ride
 * - uphill or downhill climb_type: uphill / downhill matching the current course
 * - everything else: course direction / opposite direction
 */
export function segmentDirectionLabels(
  segment: Pick<Segment, 'segment_type' | 'climb_type'> | undefined,
  t: TFunction,
): DirectionLabels {
  if (segment?.segment_type === 'lift') {
    return {
      forward: t('segmentDetail.activityList.directions.liftUp'),
      reverse: t('segmentDetail.activityList.directions.liftDown'),
    }
  }
  if (segment?.climb_type === 'bergauf') {
    return {
      forward: t('segmentsList.elevationKinds.uphill'),
      reverse: t('segmentsList.elevationKinds.downhill'),
    }
  }
  if (segment?.climb_type === 'bergab') {
    return {
      forward: t('segmentsList.elevationKinds.downhill'),
      reverse: t('segmentsList.elevationKinds.uphill'),
    }
  }
  return {
    forward: t('segmentDetail.activityList.directions.standard'),
    reverse: t('segmentDetail.activityList.directions.reverse'),
  }
}

export function segmentDirectionLabel(
  segment: Pick<Segment, 'segment_type' | 'climb_type'> | undefined,
  isReverse: boolean,
  t: TFunction,
): string {
  const labels = segmentDirectionLabels(segment, t)
  return isReverse ? labels.reverse : labels.forward
}

/**
 * Direction label shown in an activity's segment table. Always uses the generic
 * course/opposite direction wording, and returns null for laps and checkpoint
 * courses which have no direction.
 */
export function activityEffortDirectionLabel(
  effort: Pick<SegmentEffort, 'segment_type' | 'course_kind' | 'is_reverse'>,
  t: TFunction,
): string | null {
  if (effort.segment_type === 'lap' || effort.course_kind === 'checkpoint_sequence') {
    return null
  }
  return segmentDirectionLabel(undefined, effort.is_reverse, t)
}
