import { useMemo, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { TourPoint } from '@/api/activities'
import { useTheme } from '@/lib/theme'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { ReliefCredit } from './ReliefCredit'
import { pointAt, reliefPath, tourProfile, tourView, trackPath } from './tourView'
import { useElementSize } from './useElementSize'
import { useReliefPicture } from './useReliefPicture'

/** The size of the picture and of its placeholder. */
export const TOUR_PICTURE_SIZE = 'h-[370px] sm:h-[470px] lg:h-[540px] rounded-t-2xl'

interface Props {
  lines: TourPoint[][]
  href: string
}

/** The highest of the points. */
function highest(points: readonly TourPoint[]): TourPoint | undefined {
  let top: TourPoint | undefined
  for (const point of points) {
    if (point[3] !== null && (top === undefined || point[3] > top[3]!)) top = point
  }
  return top
}

/**
 * The track on the terrain, with the elevation profile as the lower edge. A
 * pointer over the picture, a finger or the arrow keys move a point along both.
 */
export function TourPicture({ lines, href }: Props) {
  const { t } = useTranslation()
  const { theme } = useTheme()
  const { formatElevation, formatDistanceCompact } = useUnitFormatters()
  const frame = useRef<HTMLDivElement>(null)
  const size = useElementSize(frame)

  const { view, profile, track, points, top } = useMemo(() => {
    const view = tourView(lines, size)
    const points = lines.flat()
    return {
      view,
      profile: tourProfile(lines, size),
      track: view ? trackPath(lines, view) : '',
      points,
      top: highest(points),
    }
  }, [lines, size])

  const relief = view?.relief ?? null
  const picture = useReliefPicture(relief && reliefPath(relief, theme, window.devicePixelRatio || 1))

  // Without a choice the highest point is shown.
  const [chosen, setChosen] = useState<{ of: TourPoint[][]; point: TourPoint } | null>(null)
  // A point of an earlier track is not on this one.
  const point = chosen?.of === lines ? chosen.point : top
  const choose = (next: TourPoint | undefined) =>
    setChosen(current => {
      if (!next) return null
      if (current?.of === lines && current.point === next) return current
      return { of: lines, point: next }
    })
  const total = points.at(-1)?.[2] ?? 0
  const text = (at: TourPoint) =>
    at[3] === null
      ? formatDistanceCompact(at[2])
      : t('dashboardPage.profilePoint', { elevation: formatElevation(at[3]), distance: formatDistanceCompact(at[2]) })

  function follow(event: PointerEvent<HTMLDivElement>) {
    const { left, width } = event.currentTarget.getBoundingClientRect()
    if (width > 0) choose(pointAt(points, ((event.clientX - left) / width) * total))
  }

  function step(event: KeyboardEvent) {
    if (!point) return
    const change = {
      ArrowRight: total / 100,
      ArrowUp: total / 100,
      ArrowLeft: -total / 100,
      ArrowDown: -total / 100,
      PageUp: total / 10,
      PageDown: -total / 10,
      Home: -total,
      End: total,
    }[event.key]
    if (change === undefined) return
    event.preventDefault()
    const next = pointAt(points, point[2] + change)
    // Where points are far apart, the closest one can be the same again.
    choose((next === point ? points[points.indexOf(point) + Math.sign(change)] : next) ?? point)
  }

  return (
    <div
      ref={frame}
      // A finger that moves up or down still scrolls the page.
      className={cn('relative touch-pan-y overflow-hidden bg-neutral-100 dark:bg-neutral-900', TOUR_PICTURE_SIZE)}
      onPointerMove={profile ? follow : undefined}
      // After a finger is lifted the point stays where it was.
      onPointerLeave={event => event.pointerType !== 'touch' && setChosen(null)}
    >
      {relief && picture && (
        <img
          src={picture}
          alt=""
          draggable={false}
          className="absolute max-w-none"
          style={{ left: relief.left, top: relief.top, width: relief.width, height: relief.height }}
        />
      )}
      <svg
        aria-hidden="true"
        className="absolute inset-0 h-full w-full"
        fill="none"
        strokeLinejoin="round"
        strokeLinecap="round"
      >
        <path d={track} className="stroke-white dark:stroke-neutral-950" strokeOpacity={0.85} strokeWidth={6.5} />
        <path d={track} className="stroke-accent-DEFAULT" strokeWidth={3.25} />
        {profile && (
          <>
            <path d={profile.ground} className="fill-white dark:fill-neutral-950" />
            <path d={profile.line} className="stroke-accent-DEFAULT" strokeWidth={2} />
          </>
        )}
        {profile && view && point && (
          <TourPointMarks point={point} at={view.project(point[0], point[1])} profile={profile} />
        )}
      </svg>
      {/* The title below is the link for keyboard and screen reader. */}
      <Link to={href} tabIndex={-1} aria-hidden="true" draggable={false} className="absolute inset-0" />
      {profile && point && (
        <>
          <div
            role="slider"
            tabIndex={0}
            aria-label={t('dashboardPage.profile')}
            aria-valuemin={0}
            aria-valuemax={Math.round(total)}
            aria-valuenow={Math.round(point[2])}
            aria-valuetext={text(point)}
            onKeyDown={step}
            onPointerDown={follow}
            onBlur={() => setChosen(null)}
            style={{ height: profile.hitHeight }}
            className="absolute inset-x-0 bottom-0 cursor-crosshair focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT"
          />
          <div
            aria-hidden="true"
            className="pointer-events-none absolute -translate-x-1/2 -translate-y-[calc(100%+12px)] whitespace-nowrap rounded-lg bg-neutral-900 px-2.5 py-1 text-xs font-medium tabular-nums text-white dark:bg-neutral-100 dark:text-neutral-900"
            style={{
              left: `clamp(5rem, ${profile.x(point[2])}px, calc(100% - 5rem))`,
              top: point[3] === null ? size.height - 12 : profile.y(point[3]),
            }}
          >
            {text(point)}
          </div>
        </>
      )}
      {relief && picture && <ReliefCredit />}
    </div>
  )
}

function TourPointMarks({
  point,
  at: [x, y],
  profile,
}: {
  point: TourPoint
  at: [number, number]
  profile: { x: (distanceM: number) => number; y: (elevationM: number) => number }
}) {
  const mark = 'fill-accent-DEFAULT stroke-white dark:stroke-neutral-950'
  return (
    <>
      <circle cx={x} cy={y} r={7.5} strokeWidth={3} className={mark} />
      {point[3] !== null && (
        <circle cx={profile.x(point[2])} cy={profile.y(point[3])} r={5} strokeWidth={2} className={mark} />
      )}
    </>
  )
}
