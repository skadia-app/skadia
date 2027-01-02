import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { YearRidge } from '@/api/analytics'
import { fetchTrackPreviews } from '@/api/heatmap'
import { activityTitle } from './activityFacts'
import { useMeasureText, type Measure } from './measures'
import { fullDate } from './relativeDay'
import { Row, Rows } from './Row'
import { Section } from './Section'
import { SectionError } from './SectionError'
import { TrackShape } from './TrackShape'
import { trainingSums } from './TrainingWeek'
import { earlierTours } from './yearRidge'

const TOURS = 4

/** The biggest tours around this day in the years before. */
export function EarlierYears({ ridge, measure }: { ridge: YearRidge; measure: Measure }) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const tours = useMemo(() => earlierTours(ridge, measure, TOURS), [ridge, measure])
  const ids = tours.map(({ id }) => id)
  const { data, isPending, isError, refetch } = useQuery({
    queryKey: ['activities', 'track-previews', 'shapes', ids],
    queryFn: () => fetchTrackPreviews(ids, { includeLine: true }),
    enabled: ids.length > 0,
  })
  if (tours.length === 0) return null

  return (
    <Section title={t('dashboardPage.earlierYears')}>
      <Rows>
        {tours.map(tour => {
          const sums = trainingSums(tour)
          const shown = sums[measure] > 0 ? measure : 'time'
          return (
            <Row
              key={tour.id}
              to={`/activities/${tour.id}`}
              icon={
                <TrackShape
                  activity={tour}
                  preview={data?.items.find(({ id }) => id === tour.id)}
                  pending={isPending}
                />
              }
              title={activityTitle(tour)}
              value={[fullDate(tour.date), sums[shown] > 0 && text.noted(shown, sums)].filter(Boolean).join(', ')}
            />
          )
        })}
      </Rows>
      {isError && !data && <SectionError message={t('dashboardPage.errors.previews')} onRetry={() => void refetch()} />}
    </Section>
  )
}
