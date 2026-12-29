import { useEffect, useRef, useState } from 'react'
import { ApiError } from '@/api/client'
import { courseLockMessage } from './useSegmentChangeMutation'
import { useTranslation } from 'react-i18next'
import type { CourseActivity, CoursePass, Segment } from '@/api/segments'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { displayActivityTitle } from '@/lib/activityTitle'
import { formatShortLength } from '@/lib/units'
import { fmtActivityDateShort, fmtDateTimeSeconds, fmtTimeSeconds } from '@/lib/format'
import { segmentDirectionLabel } from '@/lib/segmentDirection'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { sliderWindow, needsApproval, needsBridge } from './rideCourse'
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

type Extension = NonNullable<RideTool['extension']>

function EndSlider({ extension: { line, end, moveEnd, side } }: { extension: Extension }) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  // Keep the thumb under the finger until release, even over long recordings.
  const [held, setHeld] = useState<number>()
  const centre = held ?? end
  const [min, max] = sliderWindow(centre, line.lengthM)
  const release = () => setHeld(undefined)
  const label = t(`segmentEditor.course.${side}`)
  const value = formatDistanceCompact(end, 2)
  return (
    <label className="flex items-center gap-3 tabular-nums">
      {label}
      <input
        type="range"
        min={min}
        max={max}
        step="any"
        value={end}
        aria-label={label}
        aria-valuetext={value}
        className="h-11 min-w-0 flex-1 touch-none accent-accent-DEFAULT"
        onPointerDown={e => {
          e.currentTarget.setPointerCapture?.(e.pointerId)
          setHeld(end)
        }}
        onPointerUp={release}
        onPointerCancel={release}
        onLostPointerCapture={release}
        onBlur={release}
        onChange={e => {
          const m = e.currentTarget.valueAsNumber
          const to = m === min || m === max ? m : centre + Math.round((m - centre) / 10) * 10
          moveEnd(Math.max(min, Math.min(max, to)))
        }}
        onKeyDown={e => {
          const step = e.shiftKey ? 100 : 10
          switch (e.key) {
            case 'ArrowLeft':
            case 'ArrowDown':
              moveEnd(end - step)
              break
            case 'ArrowRight':
            case 'ArrowUp':
              moveEnd(end + step)
              break
            case 'Home':
              moveEnd(0)
              break
            case 'End':
              moveEnd(line.lengthM)
              break
            default:
              return
          }
          e.preventDefault()
        }}
      />
      {value}
    </label>
  )
}

function SourceRange({ extension }: { extension: Extension }) {
  const { activity, points, visits, changeVisit, visit, confirmed, confirm, backtracks } = extension
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const place = useRef<HTMLSelectElement>(null)
  useEffect(() => {
    place.current?.focus()
  }, [])
  const tz = activity.timezone
  const date = (time: string) => fmtActivityDateShort(time, tz)
  const clock = date(points[0].time) === date(points.at(-1)!.time) ? fmtTimeSeconds : fmtDateTimeSeconds
  const index = visits.indexOf(visit)
  const bridge = t('segmentEditor.ride.bridge', { length: formatShortLength(visit.offset, options) })
  return (
    <div className="space-y-1 text-sm">
      <strong className="break-words">
        {displayActivityTitle(activity, t('activityMiniCard.fallbackTitle'))} · {date(activity.started_at)}
      </strong>
      <label className="flex items-center gap-2">
        {t('segmentEditor.ride.visit')}
        <select
          ref={place}
          value={index}
          onChange={e => changeVisit(visits[Number(e.target.value)])}
          className="min-h-11 min-w-0 rounded border border-neutral-200 dark:border-neutral-700 bg-white px-2 dark:bg-neutral-900"
        >
          {visits.map((v, i) => (
            <option key={v.at} value={i}>
              {i + 1} · {clock(v.time, tz)} · {formatShortLength(v.offset, options)}
            </option>
          ))}
        </select>
      </label>
      <EndSlider key={index} extension={extension} />
      {needsApproval(visit.offset) ? (
        <label className="flex min-h-11 items-center gap-2">
          <input type="checkbox" checked={confirmed} onChange={e => confirm(e.target.checked)} />
          {bridge} · {t('segmentEditor.ride.confirm')}
        </label>
      ) : needsBridge(visit.offset) ? (
        <p>{bridge}</p>
      ) : null}
      {backtracks && <p role="status">{t('segmentEditor.ride.backtracks')}</p>}
    </div>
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

export function CourseRide({
  ride,
  segment,
  length,
  onDraw,
}: {
  ride: RideTool
  segment: Segment
  length: number
  onDraw: () => void
}) {
  const { t } = useTranslation()
  const { failure, picked, choice } = ride
  if (ride.extension) return <SourceRange extension={ride.extension} />
  if (ride.sourceSide)
    return (
      <div className="space-y-2 text-sm">
        <LoadState ride={ride} />
        {failure && <BarButton label={t('segmentEditor.ride.draw')} onClick={onDraw} />}
      </div>
    )
  if (picked && choice)
    return <RideRange ride={ride} picked={picked} choice={choice} segment={segment} length={length} />
  return <RideList ride={ride} segment={segment} length={length} />
}
