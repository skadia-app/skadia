import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { useAllSummits } from '@/hooks/useSummitCollection'
import { useCapabilities } from '@/hooks/useCapabilities'
import { yearOf } from '@/lib/accountDay'
import { summitCollectionAvailable } from '@/lib/deploymentCapabilities'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { shortDate } from './relativeDay'
import { Row, Rows } from './Row'
import { ACTION_CLASS, Section } from './Section'
import { SectionError } from './SectionError'
import { Skeleton } from './Skeleton'

const SUMMITS = 5

/** The summits visited for the first time in a year, the newest first. */
export function FirstSummits({ year }: { year: number }) {
  const { t } = useTranslation()
  const { formatElevation } = useUnitFormatters()
  // Without the data of summits the collection answers with an error.
  const capabilities = useCapabilities()
  const available = summitCollectionAvailable(capabilities.data)
  const collection = useAllSummits(available)

  const source = available ? collection : capabilities
  if (source.data === undefined) {
    return source.isError ? (
      <SectionError message={t('dashboardPage.errors.summits')} onRetry={() => void source.refetch()} />
    ) : (
      // The section next to it does not move while this one is loading.
      <Skeleton className="h-64" />
    )
  }
  const summits = (collection.data ?? [])
    .flatMap(summit => {
      const day = summit.first_visit_day
      // An older server tells neither the day nor whether there is a name.
      if (!available || !day || yearOf(day) !== year || summit.category !== 'summit' || summit.unnamed) return []
      return [{ ...summit, day }]
    })
    .sort((a, b) => b.day.localeCompare(a.day) || b.first_visit.localeCompare(a.first_visit))
  if (summits.length === 0) return null

  return (
    <Section
      title={t('dashboardPage.firstSummits', { year })}
      action={
        summits.length > SUMMITS && (
          <Link to="/summits" className={ACTION_CLASS}>
            {t('dashboardPage.moreSummits')}
          </Link>
        )
      }
    >
      <Rows>
        {summits.slice(0, SUMMITS).map(summit => (
          <Row
            key={`${summit.osm_type}${summit.osm_id}`}
            icon={
              <svg aria-hidden="true" viewBox="0 0 12 10" className="h-2.5 w-3 shrink-0 fill-accent-DEFAULT">
                <path d="M6 0L12 10H0Z" />
              </svg>
            }
            title={summit.name}
            value={[summit.elevation_m !== null && formatElevation(summit.elevation_m), shortDate(summit.day)]
              .filter(Boolean)
              .join(', ')}
          />
        ))}
      </Rows>
    </Section>
  )
}
