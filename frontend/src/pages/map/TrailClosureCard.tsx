import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronLeft, ChevronRight, X } from 'lucide-react'
import { ApiError } from '@/api/client'
import { fetchGeoNotice, type GeoNotice, type NoticeParty } from '@/api/geoNotices'
import { NoticeCredit } from '@/components/map/NoticeCredit'
import { computeInitialPopoverPosition } from '@/components/map/trackInspectorGeometry'
import { Spinner } from '@/components/ui/Spinner'
import { fmtDateMedium, fmtDateTime } from '@/lib/format'
import { languageName, noticeText } from '@/lib/noticeText'
import type { ClosureSelection } from './useTrailClosures'

const INSETS = { top: 12, right: 12, bottom: 12, left: 12 }
const ICON_BUTTON =
  'p-1 rounded-md text-neutral-500 hover:text-neutral-800 hover:bg-neutral-200/60 dark:hover:text-neutral-200 dark:hover:bg-neutral-800 cursor-pointer transition-colors disabled:opacity-40 disabled:cursor-not-allowed pointer-coarse:p-2.5'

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

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex gap-2">
      <dt className="w-24 shrink-0 text-neutral-500 dark:text-neutral-400">{label}</dt>
      <dd className="min-w-0 flex-1">{children}</dd>
    </div>
  )
}

function PartyName({ party: { name, url } }: { party: NoticeParty }) {
  if (!url) return name
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" className="text-accent-DEFAULT hover:underline">
      {name}
    </a>
  )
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
        <Row label={t('map.closures.when')}>
          {period}
          {notice.end_provisional && (
            <div>{t('map.closures.provisionalEnd', { date: fmtNoticeDay(notice.last_day) })}</div>
          )}
        </Row>
        <Row label={t('map.closures.reason')}>{t(`map.closures.reasons.${notice.reason}`)}</Row>
        <Row label={t('map.closures.affected')}>
          {affected}
          {notice.one_way && <div>{t('map.closures.oneWay')}</div>}
        </Row>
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
        <Row label={t('map.closures.publisher')}>
          <PartyName party={notice.publisher} />
        </Row>
        {notice.organization && (
          <Row label={t('map.closures.organization')}>
            <PartyName party={notice.organization} />
          </Row>
        )}
        <Row label={t('map.closures.credit')}>
          <NoticeCredit credit={notice.credit} source={notice.source} />
        </Row>
        <Row label={t('map.closures.loadedFrom')}>
          <PartyName party={notice.source} />
        </Row>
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

  const panelRef = useRef<HTMLDivElement>(null)
  const [position, setPosition] = useState(point)
  useLayoutEffect(() => {
    const [panel, container] = [panelRef.current, containerRef.current]
    if (!panel || !container) return
    const place = () => {
      const size = { width: container.clientWidth, height: container.clientHeight }
      const own = { width: panel.offsetWidth, height: panel.offsetHeight }
      setPosition(computeInitialPopoverPosition(point, size, own, INSETS))
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(panel)
    observer.observe(container)
    return () => observer.disconnect()
  }, [point, containerRef])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      if (document.querySelector('[aria-modal="true"], [role="menu"], [role="listbox"]')) return
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-label={t('map.closures.card')}
      style={{ '--x': `${position.x}px`, '--y': `${position.y}px` } as React.CSSProperties}
      className="absolute z-30 flex max-h-[min(26rem,calc(100%-1.5rem))] flex-col overflow-hidden rounded-xl border border-neutral-200 bg-white text-xs text-neutral-700 shadow-xl max-sm:inset-x-2 max-sm:bottom-2 max-sm:max-h-[60%] sm:left-(--x) sm:top-(--y) sm:w-80 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
    >
      <div className="flex items-center gap-1 border-b border-neutral-200 bg-neutral-50 py-1.5 pr-1.5 pl-3 dark:border-neutral-800 dark:bg-neutral-900/70">
        <span className="min-w-0 flex-1 truncate font-semibold">
          {notice ? t(`map.closures.kinds.${notice.kind}`) : t('map.closures.card')}
        </span>
        {ids.length > 1 && (
          <>
            <button
              type="button"
              className={ICON_BUTTON}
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
              className={ICON_BUTTON}
              aria-label={t('map.closures.next')}
              disabled={index === ids.length - 1}
              onClick={() => setIndex(index + 1)}
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </>
        )}
        <button type="button" className={ICON_BUTTON} aria-label={t('common.close')} onClick={onClose}>
          <X className="h-4 w-4" />
        </button>
      </div>
      <div className="min-h-0 overflow-y-auto [overflow-wrap:anywhere]">
        {gone ? (
          <p className="px-3 py-3">{t('map.closures.gone')}</p>
        ) : notice ? (
          <NoticeDetails notice={notice} />
        ) : error ? (
          <div className="flex items-center justify-between gap-2 px-3 py-3">
            <p>{t('map.closures.loadFailed')}</p>
            <button
              type="button"
              className="text-accent-DEFAULT hover:underline cursor-pointer"
              onClick={() => void refetch()}
            >
              {t('common.retry')}
            </button>
          </div>
        ) : (
          <div className="flex justify-center py-4">
            <Spinner />
          </div>
        )}
      </div>
    </div>
  )
}
