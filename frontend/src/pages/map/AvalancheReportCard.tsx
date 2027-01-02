import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import {
  fetchAvalancheReport,
  type AvalancheProblem,
  type AvalancheRating,
  type AvalancheReport,
  type ReportBand,
} from '@/api/geoNotices'
import { DangerLevel } from '@/components/map/DangerLevel'
import { NoticeCredit } from '@/components/map/NoticeCredit'
import { fmtDateTime, formatList } from '@/lib/format'
import { languageName, noticeText } from '@/lib/noticeText'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { CardPlaceholder, CardRow, MapCard, PartyName } from './MapCard'
import type { AvalancheSelection } from './useAvalancheReports'

/** Where and when a statement applies: "above 2,400 m, later in the day". */
function useBand(): (band: ReportBand) => string {
  const { t } = useTranslation()
  const { formatElevation } = useUnitFormatters()
  const height = (value: string) => formatElevation(Number(value))
  const altitudes = ({ above, below }: ReportBand) => {
    if (above && below && above !== 'treeline' && below !== 'treeline')
      return [t('map.avalanche.between', { from: height(above), to: height(below) })]
    return [
      above &&
        (above === 'treeline' ? t('map.avalanche.aboveTreeline') : t('map.avalanche.above', { height: height(above) })),
      below &&
        (below === 'treeline' ? t('map.avalanche.belowTreeline') : t('map.avalanche.below', { height: height(below) })),
    ]
  }
  return band =>
    [
      ...altitudes(band),
      (band.time === 'earlier' || band.time === 'later') && t(`map.avalanche.times.${band.time}`),
      band.unclear && t('map.avalanche.unclear'),
    ]
      .filter(Boolean)
      .join(', ')
}

function Rating({ rating }: { rating: AvalancheRating }) {
  const { t } = useTranslation()
  const band = useBand()(rating)
  const { level, step = '', no_level } = rating
  const text = no_level
    ? t(`map.avalanche.noLevel.${no_level}`)
    : `${level}${step}, ${t(`map.avalanche.levels.${level}`)}`
  return <li>{band ? `${band}: ${text}` : text}</li>
}

function Problem({ problem }: { problem: AvalancheProblem }) {
  const { t } = useTranslation()
  const band = useBand()(problem)
  const aspects = problem.aspects.map(aspect => t(`map.avalanche.aspects.${aspect}`))
  // Every direction is no limit.
  const where = [band, aspects.length < 8 && aspects.join(' ')].filter(Boolean).join(', ')
  return (
    <li>
      {t(`map.avalanche.problems.${problem.type}`)}
      {where && `: ${where}`}
    </li>
  )
}

/** The highest level, or the reason why there is none. */
function Level({ report, over }: { report: AvalancheReport; over: boolean }) {
  const { t } = useTranslation()
  const { level, no_level, ratings } = report
  if (level === null) return <p className="font-medium">{t(`map.avalanche.noLevel.${no_level ?? 'unreadable'}`)}</p>
  const step = ratings.length === 1 ? (ratings[0].step ?? '') : ''
  const name = t(`map.avalanche.levels.${level}`)
  if (over) return <p>{t('map.avalanche.lastLevel', { level: `${level}${step}`, name })}</p>
  return (
    <p className="flex items-center gap-2 text-sm font-semibold text-neutral-900 dark:text-neutral-100">
      <DangerLevel level={level} text={`${level}${step}`} />
      {t('map.avalanche.level', { name })}
    </p>
  )
}

function Words({ report }: { report: AvalancheReport }) {
  const { t, i18n } = useTranslation()
  const title = noticeText(report.titles, i18n.language)
  const text = noticeText(report.texts, i18n.language)
  const foreign = [...new Set([title?.foreign, text?.foreign])].filter(code => typeof code === 'string')
  if (!title && !text) return null
  return (
    <div className="space-y-1">
      {title && (
        <p lang={title.foreign ?? undefined} className="font-semibold">
          {title.text}
        </p>
      )}
      {text && (
        <p lang={text.foreign ?? undefined} className="whitespace-pre-line">
          {text.text}
        </p>
      )}
      {foreign.length > 0 && (
        <p className="text-neutral-500 dark:text-neutral-400">
          {t('map.closures.textLanguage', {
            language: formatList(foreign.map(code => languageName(code, i18n.language))),
          })}
        </p>
      )}
    </div>
  )
}

const isLimited = ({ above, below, time, unclear }: ReportBand) =>
  Boolean(above || below || unclear || time !== 'all_day')

function ReportDetails({ report, now, outdated }: { report: AvalancheReport; now: number; outdated: boolean }) {
  const { t } = useTranslation()
  const { ratings, problems, published, last_success } = report
  const over = Date.parse(report.until) / 1000 <= now
  // It never had a level that could be over.
  const overWithoutReport = over && report.no_level === 'no_report'
  const fetched = last_success && fmtDateTime(last_success)
  return (
    <div className="space-y-2 px-3 py-2.5">
      {over && (
        <p className="font-medium text-amber-700 dark:text-amber-300">
          {t(overWithoutReport ? 'map.avalanche.overWithoutReport' : 'map.avalanche.over', {
            date: fmtDateTime(report.until),
          })}
        </p>
      )}
      {outdated && fetched && (
        <p className="text-amber-700 dark:text-amber-300">{t('map.avalanche.stale', { date: fetched })}</p>
      )}
      {!overWithoutReport && <Level report={report} over={over} />}
      <Words report={report} />
      <dl className="space-y-1">
        <CardRow label={t('map.avalanche.valid')}>
          {t('map.closures.period', { from: fmtDateTime(report.from), until: fmtDateTime(report.until) })}
        </CardRow>
        {published && <CardRow label={t('map.avalanche.published')}>{fmtDateTime(published)}</CardRow>}
        {ratings.length > 1 || ratings.some(isLimited) ? (
          <CardRow label={t('map.avalanche.ratings')}>
            <ul className="space-y-0.5">
              {ratings.map((rating, i) => (
                <Rating key={i} rating={rating} />
              ))}
            </ul>
          </CardRow>
        ) : null}
        {problems.length > 0 && (
          <CardRow label={t('map.avalanche.problemsTitle')}>
            <ul className="space-y-0.5">
              {problems.map((problem, i) => (
                <Problem key={i} problem={problem} />
              ))}
            </ul>
          </CardRow>
        )}
      </dl>
      <a
        href={report.url}
        target="_blank"
        rel="noopener noreferrer"
        className="inline-block text-accent-DEFAULT hover:underline"
      >
        {t('map.avalanche.openReport')}
      </a>
      <dl className="space-y-1 border-t border-neutral-200 pt-2 dark:border-neutral-800">
        <CardRow label={t('map.closures.publisher')}>
          <PartyName party={report.publisher} />
        </CardRow>
        <CardRow label={t('map.closures.credit')}>
          <NoticeCredit credit={report.credit} source={report.source} />
        </CardRow>
      </dl>
      <p>{t('map.avalanche.shortened')}</p>
      {!outdated && fetched && (
        <p className="text-neutral-500 dark:text-neutral-400">{t('map.avalanche.asOf', { date: fetched })}</p>
      )}
    </div>
  )
}

/** The avalanche report for the region of a click. It follows the region: the next report replaces it. */
export function AvalancheReportCard({
  selection: { region, point },
  tileState,
  now,
  containerRef,
  onClose,
}: {
  selection: AvalancheSelection
  /** Changes with the reports. */
  tileState: string | undefined
  /** Time of the server in seconds. */
  now: number
  containerRef: React.RefObject<HTMLElement | null>
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const {
    data: report,
    error,
    refetch,
  } = useQuery({
    queryKey: ['geo-notices', 'avalanche', 'report', region, tileState],
    queryFn: () => fetchAvalancheReport(region),
    staleTime: 60_000,
    // Without a network the request has to fail, or nobody learns of it.
    networkMode: 'always',
    // Its source can fail while the card is open, which changes no tiles.
    refetchInterval: 5 * 60_000,
    // The card is made anew for another region, so this is an earlier report for the same one.
    placeholderData: previous => previous,
    retry: (count, failure) => !(failure instanceof ApiError && failure.status === 404) && count < 2,
  })
  const gone = error instanceof ApiError && error.status === 404
  const name = report && noticeText(report.names, i18n.language)?.text

  return (
    <MapCard
      label={t('map.avalanche.card')}
      title={name ?? t('map.avalanche.card')}
      point={point}
      containerRef={containerRef}
      onClose={onClose}
    >
      {gone ? (
        <CardPlaceholder message={t('map.avalanche.gone')} />
      ) : report ? (
        // Also when it could not be asked for again.
        <ReportDetails report={report} now={now} outdated={report.stale || error !== null} />
      ) : error ? (
        <CardPlaceholder message={t('map.avalanche.loadFailed')} onRetry={() => void refetch()} />
      ) : (
        <CardPlaceholder />
      )}
    </MapCard>
  )
}
