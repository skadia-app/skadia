import type { SearchFailure } from './useSearchPages'
import { memo } from 'react'
import { useTranslation } from 'react-i18next'
import { AlertCircle, CalendarDays, Clock3, Info, Mountain, Route, SearchX } from 'lucide-react'
import type { MapSearchItem, MapSearchPage, MapSum, PassageItem, OutingTotals } from '@/api/mapSearch'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateCompact, fmtDuration, fmtNumber, fmtTimeSeconds, fmtDateTimeSeconds } from '@/lib/format'
import { modifierLabel } from '@/lib/sportModifiers'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export function MatchSport({ item, withDate }: { item: MapSearchItem; withDate?: boolean }) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { options } = useUnitFormatters()
  const passage = 'occurrence' in item
  const sports = (passage ? [item] : item.sports).map(sport => {
    const label = sportDetailLabel(sport.sport_type, sport.sub_type, language)
    return sport.is_electric ? `${label} · ${modifierLabel('is_electric', language)}` : label
  })
  if (!sports.length) return null
  return (
    <span className="block text-xs text-neutral-600 dark:text-neutral-300">
      {passage ? (
        <>
          <span className="block tabular-nums">
            {t('map.tourSearch.passages.occurrence', {
              number: fmtNumber(item.occurrence),
              time: (withDate ? fmtDateTimeSeconds : fmtTimeSeconds)(item.started_at, item.timezone, options.locale),
            })}
          </span>
          {sports[0]}
        </>
      ) : (
        t('map.tourSearch.results.match', { sports: [...new Set(sports)].join(', ') })
      )}
    </span>
  )
}

export function PassageMeasurements({ item }: { item: PassageItem }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const metric = (Icon: typeof Route, label: string, value: string) => (
    <span className="inline-flex items-center gap-1">
      <Icon className="size-3.5" aria-hidden />
      <span className="sr-only">{label}</span>
      {value}
    </span>
  )
  return (
    <span className="flex flex-wrap gap-x-3 gap-y-1 tabular-nums text-xs font-medium">
      {metric(Clock3, t('map.tourSearch.results.duration'), fmtDuration(item.duration_s))}
      {metric(Route, t('map.tourSearch.results.distance'), units.formatDistanceCompact(item.distance_m, 2))}
      {metric(Mountain, t('map.tourSearch.results.ascent'), units.formatElevation(item.elevation_gain_m))}
    </span>
  )
}

export const ResultSummary = memo(function ResultSummary({ page }: { page: MapSearchPage }) {
  const { t } = useTranslation()
  const { total, totals } = page
  if (totals) return <AreaSummary total={total} totals={totals} />
  return (
    <details className="px-3 border-b border-neutral-200 dark:border-neutral-700">
      <summary className="flex items-center justify-between cursor-pointer py-2 text-sm font-semibold focus-visible:ring-inset focus-visible:ring-2 focus-visible:ring-accent-DEFAULT">
        <span aria-live="polite">{t('map.tourSearch.passages.count', { count: total, number: fmtNumber(total) })}</span>
        <Info size={16} aria-hidden />
      </summary>
      <p className="pb-2 text-xs text-neutral-600 dark:text-neutral-300">{t('map.tourSearch.passages.timing')}</p>
    </details>
  )
})

function AreaSummary({ total, totals }: { total: number; totals: OutingTotals }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const date = (value: string | null, zone?: string) =>
    value ? fmtDateCompact(value, zone, units.options.locale) : '—'
  const first = date(totals.first_started_at, totals.first_timezone)
  const last = date(totals.last_started_at, totals.last_timezone)
  const metric = (label: string, Icon: typeof Route, measure: MapSum, value: string) => (
    <div className="min-w-0">
      <dt className="flex items-center gap-1 text-[11px] text-neutral-600 dark:text-neutral-400">
        <Icon className="size-3.5 shrink-0" aria-hidden="true" />
        {label}
      </dt>
      <dd className="font-semibold tabular-nums text-sm wrap-anywhere">{value}</dd>
      {measure.count < total && (
        <dd className="text-[11px] text-neutral-500 dark:text-neutral-400">
          {t('map.tourSearch.results.measured', { measured: fmtNumber(measure.count), total: fmtNumber(total) })}
        </dd>
      )}
    </div>
  )
  return (
    <div className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-2.5 space-y-2 text-xs">
      <div className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1">
        <h3 aria-live="polite" className="font-semibold text-sm">
          {t('map.tourSearch.results.count', { count: total, number: fmtNumber(total) })}
        </h3>
        <span className="flex items-center gap-1 tabular-nums text-neutral-600 dark:text-neutral-300">
          <CalendarDays className="size-3.5" aria-hidden="true" />
          {first === last ? first : `${first} – ${last}`}
        </span>
      </div>
      <p className="text-neutral-600 dark:text-neutral-300">{t('map.tourSearch.results.totals')}</p>
      <dl className="grid grid-cols-3 gap-2">
        {metric(
          t('map.tourSearch.results.distance'),
          Route,
          totals.distance_m,
          units.formatDistance(totals.distance_m.sum),
        )}
        {metric(
          t('map.tourSearch.results.ascent'),
          Mountain,
          totals.elevation_gain_m,
          units.formatElevation(totals.elevation_gain_m.sum),
        )}
        {metric(t('map.tourSearch.results.duration'), Clock3, totals.duration_s, fmtDuration(totals.duration_s.sum))}
      </dl>
      {totals.elapsed_fallback_count > 0 && (
        <p className="text-neutral-600 dark:text-neutral-300">
          {t('map.tourSearch.results.elapsed', {
            count: totals.elapsed_fallback_count,
            number: fmtNumber(totals.elapsed_fallback_count),
          })}
        </p>
      )}
    </div>
  )
}

export function Incomplete({ passages }: { passages: boolean }) {
  const { t } = useTranslation()
  return (
    <p
      role="status"
      className="flex gap-1.5 px-3 py-2 text-xs text-amber-800 dark:text-amber-200 bg-amber-50 dark:bg-amber-950/30"
    >
      <AlertCircle className="size-4 shrink-0" aria-hidden="true" />
      {t(passages ? 'map.tourSearch.passages.incomplete' : 'map.tourSearch.results.incomplete')}
    </p>
  )
}

export function EmptyResults({ passages }: { passages: boolean }) {
  const { t } = useTranslation()
  return (
    <p
      role="status"
      className="flex items-center justify-center gap-2 p-5 text-sm text-neutral-600 dark:text-neutral-300"
    >
      <SearchX className="size-5 shrink-0" aria-hidden="true" />
      {t(passages ? 'map.tourSearch.passages.empty' : 'map.tourSearch.results.empty')}
    </p>
  )
}

export function ResultProgress({
  retry,
  passages,
  reason = 'error',
}: {
  retry?: () => void
  passages?: boolean
  reason?: SearchFailure
}) {
  const { t } = useTranslation()
  return retry ? (
    <div role="alert" className="flex flex-wrap gap-2 justify-center items-center p-3 text-xs">
      <span className="text-red-700 dark:text-red-300">
        {t(passages ? `map.tourSearch.passages.${reason}` : 'map.trackInspector.loadError')}
      </span>
      <button
        type="button"
        className="rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 cursor-pointer hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        onClick={retry}
      >
        {t('map.trackInspector.retry')}
      </button>
    </div>
  ) : (
    <p role="status" className="flex items-center justify-center gap-2 p-4 text-sm">
      <Spinner />
      {t(passages ? 'map.tourSearch.passages.loading' : 'map.trackInspector.loading')}
    </p>
  )
}
