import { useMemo } from 'react'
import type { ActivitySummary } from '@/api/activitySummary'
import type { TrackPreviewItem } from '@/api/heatmap'
import { SportIcon } from '@/components/SportIcon'
import { trackShapes } from '@/lib/trackShapes'

/** The shape of a track, or the sport without one. */
export function TrackShape({
  activity,
  preview,
  pending,
}: {
  activity: Pick<ActivitySummary, 'sport_type' | 'sub_type' | 'is_electric'>
  preview: TrackPreviewItem | undefined
  pending: boolean
}) {
  const shape = useMemo(() => trackShapes([preview?.track_geojson]), [preview?.track_geojson])
  return (
    <span aria-hidden="true" className="flex h-7 w-9 shrink-0 items-center justify-center">
      {shape ? (
        <svg
          viewBox={shape.viewBox}
          className="h-full w-full overflow-visible stroke-accent-DEFAULT"
          fill="none"
          strokeWidth={1.75}
          strokeLinejoin="round"
          strokeLinecap="round"
        >
          <path d={shape.paths[0]} vectorEffect="non-scaling-stroke" />
        </svg>
      ) : (
        !pending && (
          <SportIcon
            sport={activity.sport_type}
            subType={activity.sub_type}
            isElectric={activity.is_electric}
            className="size-5.5 text-neutral-600 dark:text-neutral-400"
          />
        )
      )}
    </span>
  )
}
