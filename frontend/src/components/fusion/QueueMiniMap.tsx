import { memo, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { RecordingPreview } from '@/api/recordingGroups'
import { getSourceColor } from '@/lib/comparisonColors'
import { trackShapes } from '@/lib/trackShapes'

export default memo(function QueueMiniMap({ recordings }: { recordings: RecordingPreview[] }) {
  const { t } = useTranslation()
  const map = useMemo(() => trackShapes(recordings.map(({ track_geojson }) => track_geojson)), [recordings])
  if (!map) return null
  return (
    <svg
      role="img"
      aria-label={t('recordingCards.tracks', { count: map.paths.filter(Boolean).length })}
      viewBox={map.viewBox}
      className="block h-40 w-full rounded-lg bg-neutral-100 dark:bg-neutral-800"
      fill="none"
      strokeWidth={2.25}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {/* Paint the first recordings last so the primary stays visible on shared sections. */}
      {map.paths
        .map(
          (path, index) =>
            path && (
              <path
                key={recordings[index].id}
                d={path}
                vectorEffect="non-scaling-stroke"
                stroke={getSourceColor(index)}
              />
            ),
        )
        .reverse()}
    </svg>
  )
})
