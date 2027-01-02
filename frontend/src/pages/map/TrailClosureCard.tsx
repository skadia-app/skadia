import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronLeft, ChevronRight } from 'lucide-react'
import { ApiError } from '@/api/client'
import { fetchGeoNotice, type GeoNotice } from '@/api/geoNotices'
import { NoticeCredit } from '@/components/map/NoticeCredit'
import { fmtDateMedium, fmtDateTime } from '@/lib/format'
import { languageName, noticeText } from '@/lib/noticeText'
import { CARD_BUTTON, CardPlaceholder, CardRow, MapCard, PartyName } from './MapCard'
import type { ClosureSelection } from './useTrailClosures'

// Always with the year: a notice can last from one into the next.
const fmtNoticeDay = (day: string) => fmtDateMedium(day, 'UTC')

export function usePeriod({ first_day, last_day, end_provisional, day_from, day_until }: GeoNotice): string {
  const { t } = useTranslation()
  const from = fmtNoticeDay(first_day)
  const days = end_provisional
    ? t('map.closures.openEnd', { from })
    : first_day === last_day
      ? from
      : t('map.closures.period', { from, until: fmtNoticeDay(last_day) })
  if (!day_from || !day_until) return days
  return `${days}, ${t('map.closures.daily', { from: day_from, until: day_until })}`
}

function NoticeDetails({ notice }: { notice: GeoNotice }) {
  const { t, i18n } = useTranslation()
  const language = i18n.language
  const title = noticeText(notice.names, language)
  const text = noticeText(notice.descriptions, language)
  const foreign = [...new Set([title?.foreign, text?.foreign])].filter(code => typeof code === 'string')
  const period = usePeriod(notice)
  const list = new Intl.ListFormat(language, { type: 'conjunction' })
  const affected = list.format(notice.activities.map(activity => t(`map.closures.activities.${activity}`)))
  return (
    <div className="space-y-2 px-3 py-2.5">
      <h3 lang={title?.foreign ?? undefined} className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
        {title?.text ?? t(`map.closures.kinds.${notice.kind}`)}
      </h3>
      <dl className="space-y-1">
        <CardRow label={t('map.closures.when')}>
          {period}
          {notice.end_provisional && (
            <div>{t('map.closures.provisionalEnd', { date: fmtNoticeDay(notice.last_day) })}</div>
          )}
        </CardRow>
        <CardRow label={t('map.closures.reason')}>{t(`map.closures.reasons.${notice.reason}`)}</CardRow>
        <CardRow label={t('map.closures.affected')}>
          {affected}
          {notice.one_way && <div>{t('map.closures.oneWay')}</div>}
        </CardRow>
      </dl>
      <div>
        <p lang={text?.foreign ?? undefined} className="whitespace-pre-line">
          {text?.text ?? t('map.closures.noText')}
        </p>
        {foreign.length > 0 && (
          <p className="mt-1 text-neutral-500 dark:text-neutral-400">
            {t('map.closures.textLanguage', {
              language: list.format(foreign.map(code => languageName(code, language))),
            })}
          </p>
        )}
      </div>
      {notice.url && (
        <a
          href={notice.url}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-block text-accent-DEFAULT hover:underline"
        >
          {t('map.closures.openNotice')}
        </a>
      )}
      <dl className="space-y-1 border-t border-neutral-200 pt-2 dark:border-neutral-800">
        <CardRow label={t('map.closures.publisher')}>
          <PartyName party={notice.publisher} />
        </CardRow>
        {notice.organization && (
          <CardRow label={t('map.closures.organization')}>
            <PartyName party={notice.organization} />
          </CardRow>
        )}
        <CardRow label={t('map.closures.credit')}>
          <NoticeCredit credit={notice.credit} source={notice.source} />
        </CardRow>
        <CardRow label={t('map.closures.loadedFrom')}>
          <PartyName party={notice.source} />
        </CardRow>
      </dl>
      {notice.last_success && (
        <p className={notice.stale ? 'text-amber-700 dark:text-amber-300' : 'text-neutral-500 dark:text-neutral-400'}>
          {t(notice.stale ? 'map.closures.stale' : 'map.closures.asOf', { date: fmtDateTime(notice.last_success) })}
        </p>
      )}
    </div>
  )
}

/** The notices at the place of a click: next to it, or at the bottom of a narrow window. */
export function TrailClosureCard({
  selection: { ids, point },
  containerRef,
  onClose,
}: {
  selection: ClosureSelection
  containerRef: React.RefObject<HTMLElement | null>
  onClose: () => void
}) {
  const { t } = useTranslation()
  const [index, setIndex] = useState(0)
  const {
    data: notice,
    error,
    refetch,
  } = useQuery({
    queryKey: ['geo-notices', 'detail', ids[index]],
    queryFn: () => fetchGeoNotice(ids[index]),
    staleTime: 60_000,
    retry: (count, failure) => !(failure instanceof ApiError && failure.status === 404) && count < 2,
  })
  const gone = error instanceof ApiError && error.status === 404

  return (
    <MapCard
      label={t('map.closures.card')}
      title={notice ? t(`map.closures.kinds.${notice.kind}`) : t('map.closures.card')}
      actions={
        ids.length > 1 && (
          <>
            <button
              type="button"
              className={CARD_BUTTON}
              aria-label={t('map.closures.previous')}
              disabled={index === 0}
              onClick={() => setIndex(index - 1)}
            >
              <ChevronLeft className="h-4 w-4" />
            </button>
            <span className="tabular-nums" aria-live="polite">
              {t('map.closures.position', { index: index + 1, count: ids.length })}
            </span>
            <button
              type="button"
              className={CARD_BUTTON}
              aria-label={t('map.closures.next')}
              disabled={index === ids.length - 1}
              onClick={() => setIndex(index + 1)}
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </>
        )
      }
      point={point}
      containerRef={containerRef}
      onClose={onClose}
    >
      {gone ? (
        <CardPlaceholder message={t('map.closures.gone')} />
      ) : notice ? (
        <NoticeDetails notice={notice} />
      ) : error ? (
        <CardPlaceholder message={t('map.closures.loadFailed')} onRetry={() => void refetch()} />
      ) : (
        <CardPlaceholder />
      )}
    </MapCard>
  )
}
