import { useEffect, useRef } from 'react'
import { ApiError } from '@/api/client'
import { courseLockMessage } from './useSegmentChangeMutation'
import { useTranslation } from 'react-i18next'
import type { CourseActivity, CoursePass, Segment } from '@/api/segments'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtActivityDateShort, fmtTimeSeconds } from '@/lib/format'
import { segmentDirectionLabel } from '@/lib/segmentDirection'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { BarButton } from './SegmentEditorBar'
import { useTrackRange } from './TrackModeBottomBar'
import type { RideTool } from './useCourseRide'

function RideTitle({ activity: a }: { activity: CourseActivity }) {
  const { t, i18n } = useTranslation()
  return (
    <span className="flex flex-wrap items-baseline gap-x-3 text-left">
      <strong className="break-words">{a.title || t('activityMiniCard.fallbackTitle')}</strong>
      <span>{fmtActivityDateShort(a.started_at, a.timezone)}</span>
      <span>{sportLabel(a.sport_type, undefined, { language: supportedLanguageFrom(i18n.language) })}</span>
      <span>{a.device || t('devicePages.unknownDevice')}</span>
    </span>
  )
}

type Comparison = { segment: Segment; length: number }
function PassDetails({
  activity: a,
  pass: p,
  segment,
  length,
}: { activity: CourseActivity; pass: CoursePass } & Comparison) {
  const { t } = useTranslation()
  const { formatDistanceCompact: format } = useUnitFormatters()
  const diff = p.distance_m - length
  return (
    <span className="flex flex-wrap items-center gap-x-3 text-xs tabular-nums">
      <span>{fmtTimeSeconds(p.started_at, a.timezone)}</span>
      <span>{segmentDirectionLabel(segment, p.reversed, t)}</span>
      <span>
        {format(p.distance_m, 2)} ({diff > 0 ? '+' : ''}
        {format(diff, 2)})
      </span>
    </span>
  )
}

function RideRange({
  segment,
  length,
  ride,
  picked,
  choice,
}: Comparison & {
  ride: RideTool
  picked: NonNullable<RideTool['picked']>
  choice: NonNullable<RideTool['choice']>
}) {
  const { t } = useTranslation()
  const { profile, steps, startRef, handleZoomReset } = useTrackRange({
    trackPoints: picked.points,
    range: choice.range,
    onRangeChange: range => ride.choose({ ...choice, range }),
    onCommitRange: ride.fitRange,
  })
  useEffect(() => {
    startRef.current?.focus()
  }, [startRef])
  return (
    <>
      <RideTitle activity={picked.activity} />
      {picked.activity.passes.length > 1 && (
        <div className="flex flex-wrap gap-1">
          {picked.activity.passes.map(pass => (
            <button
              type="button"
              key={pass.started_at + pass.ended_at}
              className="min-h-11 rounded-lg border border-neutral-300 px-2 dark:border-neutral-600 aria-pressed:border-accent-DEFAULT aria-pressed:bg-accent-DEFAULT/10"
              aria-pressed={choice.pass === pass}
              onClick={() => {
                handleZoomReset()
                ride.selectPass(picked.points, pass)
              }}
            >
              <PassDetails activity={picked.activity} pass={pass} segment={segment} length={length} />
            </button>
          ))}
        </div>
      )}
      {profile}
      <div className="flex flex-wrap items-center gap-2">
        {steps}
        <BarButton label={t('common.back')} onClick={ride.back} />
        <button
          type="button"
          className="h-8 rounded-md border border-neutral-200 dark:border-neutral-700 px-2 text-xs aria-pressed:bg-accent-DEFAULT/10 aria-pressed:border-accent-DEFAULT"
          aria-pressed={choice.reversed}
          onClick={() => ride.choose({ ...choice, reversed: !choice.reversed })}
        >
          {t('segmentEditor.ride.reverse')}
        </button>
      </div>
    </>
  )
}

function LoadState({ ride: { loading, failure, retry } }: { ride: RideTool }) {
  const { t } = useTranslation()
  if (loading)
    return (
      <span role="status" className="flex items-center gap-2">
        <Spinner />
        {t('common.loading')}
      </span>
    )
  if (!failure) return null
  const status = failure instanceof ApiError ? failure.status : 0
  function message() {
    if (!(failure instanceof ApiError)) return t(`segmentEditor.ride.${failure}`)
    if (failure.json?.code === 'segment_course_not_editable') return courseLockMessage(failure.json.reason, t)
    if (status === 404) return t('segmentDetail.notFound')
    if (status === 429) return t('auth.errors.too_many_requests')
    if (status === 403) return t('segmentEdit.errors.forbidden')
    return t('segmentEditor.ride.loadError')
  }
  const transient = failure === 'loadError' || status >= 500 || status === 429 || status === 408
  return (
    <div role="alert">
      {message()} {transient && <BarButton label={t('common.retry')} onClick={() => retry.current?.()} />}
    </div>
  )
}

function RideList({ ride, segment, length }: Comparison & { ride: RideTool }) {
  const { t } = useTranslation()
  const { row, loading, failure, page, picking } = ride
  const selected = useRef<HTMLButtonElement>(null)
  const feedback = useRef<HTMLDivElement>(null)
  useEffect(() => {
    selected.current?.focus()
  }, [row, loading])
  useEffect(() => {
    // With an active row, an older message about the page must not take the view away from it.
    if (loading || failure || (ride.emptyPage && !row)) feedback.current?.scrollIntoView?.({ block: 'nearest' })
  }, [loading, failure, ride.emptyPage, row])
  return (
    <div className="space-y-2 text-sm">
      <h3 className="font-semibold">{t('segmentEditor.ride.take')}</h3>
      <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
        {page.activities.map(a => (
          <li key={a.id} className="py-1">
            <button
              type="button"
              ref={row === a.id ? selected : undefined}
              className="min-h-11 w-full rounded px-2 hover:bg-neutral-200 dark:hover:bg-neutral-800"
              onClick={() => ride.pick(a)}
            >
              <RideTitle activity={a} />
              {a.passes.map(p => (
                <PassDetails key={p.started_at + p.ended_at} activity={a} pass={p} segment={segment} length={length} />
              ))}
            </button>
            {picking && row === a.id && (
              <div ref={feedback}>
                <LoadState ride={ride} />
              </div>
            )}
          </li>
        ))}
      </ul>
      {!picking && (
        <div ref={feedback}>
          <LoadState ride={ride} />
          {ride.emptyPage && (page.next || !page.activities.length) ? (
            <p>{t(page.next ? 'segmentEditor.ride.noPage' : 'segmentEditor.ride.empty')}</p>
          ) : null}
        </div>
      )}
      {!loading && (!failure || picking) && page.next && (
        <BarButton label={t('devicePages.loadMore')} onClick={() => ride.more(page.next)} />
      )}
    </div>
  )
}

export function CourseRide({ ride, segment, length }: { ride: RideTool; segment: Segment; length: number }) {
  const { picked, choice } = ride
  if (picked && choice)
    return <RideRange ride={ride} picked={picked} choice={choice} segment={segment} length={length} />
  return <RideList ride={ride} segment={segment} length={length} />
}
