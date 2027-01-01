import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { ActivitySummary } from '@/api/activitySummary'
import { fetchTrackPreviews, type TrackPreviewItem } from '@/api/heatmap'
import { SportIcon } from '@/components/SportIcon'
import { trackShapes } from '@/lib/trackShapes'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useAccountToday } from '@/providers/UserProvider'
import { activityDay, activityTitle } from './activityFacts'
import { Section } from './Section'
import { SectionError } from './SectionError'

/** The newest activities with the shape of their tracks. */
export function RecentActivities({ activities }: { activities: ActivitySummary[] }) {
  const { t } = useTranslation()
  const ids = activities.map(({ id }) => id)
  const { data, isPending, isError, refetch } = useQuery({
    queryKey: ['activities', 'track-previews', ids],
    queryFn: () => fetchTrackPreviews(ids, { includeLine: true, includeNet: true }),
  })
  const previews = useMemo(() => new Map(data?.items.map(item => [item.id, item])), [data])

  return (
    <Section
      title={t('dashboardPage.recent')}
      action={
        <Link to="/activities" className="text-sm font-medium text-accent-600 hover:underline dark:text-accent-400">
          {t('dashboardPage.allActivities')}
        </Link>
      }
    >
      <ul className="-mx-4 flex snap-x scroll-px-4 gap-5 overflow-x-auto px-4 pb-2 lg:mx-0 lg:grid lg:grid-cols-5 lg:px-0">
        {activities.map(activity => (
          <li key={activity.id} className="w-40 shrink-0 snap-start sm:w-48 lg:w-auto">
            <RecentActivity activity={activity} preview={previews.get(activity.id)} pending={isPending} />
          </li>
        ))}
      </ul>
      {isError && !data && (
        <div className="mt-3">
          <SectionError message={t('dashboardPage.errors.previews')} onRetry={refetch} />
        </div>
      )}
    </Section>
  )
}

function RecentActivity({
  activity,
  preview,
  pending,
}: {
  activity: ActivitySummary
  preview: TrackPreviewItem | undefined
  pending: boolean
}) {
  const { t } = useTranslation()
  const today = useAccountToday()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const shape = useMemo(() => trackShapes([preview?.track_geojson]), [preview?.track_geojson])
  const { distance_m, elevation_gain_m, elevation_loss_m, deducted } = preview?.without_lifts ?? {}

  return (
    <Link
      to={`/activities/${activity.id}`}
      className="group block rounded-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
    >
      <span aria-hidden="true" className="mb-3 flex h-24 items-center justify-center text-accent-DEFAULT">
        {shape ? (
          <svg
            viewBox={shape.viewBox}
            className="h-full w-full"
            fill="none"
            stroke="currentColor"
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
              className="h-10 w-10 text-neutral-400 dark:text-neutral-500"
            />
          )
        )}
      </span>
      <span className="line-clamp-2 text-sm wrap-anywhere font-semibold text-neutral-900 group-hover:text-accent-DEFAULT dark:text-neutral-100">
        {activityTitle(activity)}
      </span>
      <span className="mt-0.5 block text-sm tabular-nums text-neutral-600 dark:text-neutral-400">
        {activityDay(activity, today)}
        {!!distance_m && (
          <>
            <br />
            {formatDistance(distance_m)}
          </>
        )}
        {!!elevation_gain_m && (
          <>
            <br />
            {t('dashboardPage.ascentValue', { value: formatElevation(elevation_gain_m) })}
          </>
        )}
        {!!elevation_loss_m && (
          <>
            <br />
            {t('dashboardPage.descentValue', { value: formatElevation(elevation_loss_m) })}
          </>
        )}
        {deducted && (
          <>
            <br />
            {t('dashboardPage.withoutLifts')}
          </>
        )}
      </span>
    </Link>
  )
}
