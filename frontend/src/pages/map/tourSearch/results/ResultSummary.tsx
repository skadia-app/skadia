import { useTranslation } from 'react-i18next'
import { AlertCircle, CalendarDays, Clock3, Mountain, Route, SearchX } from 'lucide-react'
import type { MapSearchItem, MapSearchPage, MapSum } from '@/api/mapSearch'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateCompact, fmtDuration, fmtNumber } from '@/lib/format'
import { modifierLabel } from '@/lib/sportModifiers'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export function MatchSport({ item }: { item: MapSearchItem }) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const sports = item.sports.map(sport => {
    const label = sportDetailLabel(sport.sport_type, sport.sub_type, language)
    return sport.is_electric ? `${label} · ${modifierLabel('is_electric', language)}` : label
  })
  if (!sports.length) return null
  return (
    <span className="block text-xs text-neutral-600 dark:text-neutral-300">
      {t('map.tourSearch.results.match', { sports: [...new Set(sports)].join(', ') })}
    </span>
  )
}

export function ResultSummary({ page }: { page: MapSearchPage }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const { total, totals } = page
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
      <dd className="font-semibold tabular-nums text-sm wrap-anywhere">{measure.sum == null ? '—' : value}</dd>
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

export function Incomplete() {
  const { t } = useTranslation()
  return (
    <p
      role="status"
      className="flex gap-1.5 px-3 py-2 text-xs text-amber-800 dark:text-amber-200 bg-amber-50 dark:bg-amber-950/30"
    >
      <AlertCircle className="size-4 shrink-0" aria-hidden="true" />
      {t('map.tourSearch.results.incomplete')}
    </p>
  )
}

export function EmptyResults() {
  const { t } = useTranslation()
  return (
    <p
      role="status"
      className="flex items-center justify-center gap-2 p-5 text-sm text-neutral-600 dark:text-neutral-300"
    >
      <SearchX className="size-5 shrink-0" aria-hidden="true" />
      {t('map.tourSearch.results.empty')}
    </p>
  )
}

export function ResultProgress({ retry }: { retry?: () => void }) {
  const { t } = useTranslation()
  return retry ? (
    <div role="alert" className="flex flex-wrap gap-2 justify-center items-center p-3 text-xs">
      <span className="text-red-700 dark:text-red-300">{t('map.trackInspector.loadError')}</span>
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
      {t('map.trackInspector.loading')}
    </p>
  )
}
