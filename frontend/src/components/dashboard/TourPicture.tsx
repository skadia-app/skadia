import { useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { TourPoint } from '@/api/activities'
import type { AreaMap } from '@/api/areaMap'
import { useTheme } from '@/lib/theme'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { mapLabels } from './mapLabels'
import { PictureCredit } from './PictureCredit'
import { POINT_CLASS, PointLabel, SLIDER_CLASS } from './PointLabel'
import {
  areaMapQuery,
  elevationRange,
  reliefPath,
  terrainStrength,
  tourProfile,
  tourView,
  trackPath,
  type PictureArea,
} from './tourView'
import { useAreaMap } from './useAreaMap'
import { useElementSize } from './useElementSize'
import { useReliefPicture } from './useReliefPicture'
import { useScrub } from './useScrub'

/** Below this width only few names have room. */
const NARROW = 640

interface Props {
  lines: TourPoint[][]
  href: string
  className: string
}

/**
 * The track on a map and, where there are mountains, on the terrain. The
 * elevation profile is cut out of the lower edge. A pointer over the picture, a
 * finger or the arrow keys move a point along both.
 */
export function TourPicture({ lines, href, className }: Props) {
  const { t } = useTranslation()
  const { theme } = useTheme()
  const { formatElevation, formatDistanceCompact } = useUnitFormatters()
  const frame = useRef<HTMLDivElement>(null)
  const size = useElementSize(frame)

  const points = useMemo(() => lines.flat(), [lines])
  const { view, profile, track, strength } = useMemo(() => {
    const view = tourView(lines, size)
    return {
      view,
      profile: tourProfile(lines, size),
      track: view ? trackPath(lines, view) : '',
      strength: terrainStrength(elevationRange(lines)),
    }
  }, [lines, size])

  const area = view?.area ?? null
  const map = useAreaMap(area && areaMapQuery(area))
  const picture = useReliefPicture(area && strength > 0 ? reliefPath(area, theme, window.devicePixelRatio || 1) : null)

  const labels = useMemo(
    () =>
      map && view?.area
        ? mapLabels(
            map,
            view.area,
            size,
            lines.map(line => line.map(([lng, lat]) => view.project(lng, lat))),
            (from, to) => profile?.top(from, to) ?? size.height,
            { most: size.width < NARROW ? 4 : 9, summits: picture !== null },
          )
        : [],
    [map, view, size, lines, profile, picture],
  )

  const total = points.at(-1)?.[2] ?? 0
  const { point, frame: pointer, slider } = useScrub(points, at => at[2], total)
  const text = (at: TourPoint) =>
    at[3] === null
      ? formatDistanceCompact(at[2])
      : t('dashboardPage.profilePoint', { elevation: formatElevation(at[3]), distance: formatDistanceCompact(at[2]) })
  const start = points[0] && view?.project(points[0][0], points[0][1])
  const marked = point && view?.project(point[0], point[1])

  return (
    <div
      ref={frame}
      // A finger that moves up or down still scrolls the page.
      className={cn('relative touch-pan-y overflow-hidden bg-[#eef0ea] dark:bg-[#1b1d1c]', className)}
      {...(profile ? pointer : {})}
    >
      {area && picture && (
        <img
          src={picture}
          alt=""
          draggable={false}
          className="absolute max-w-none [filter:contrast(.72)_brightness(1.13)_saturate(.9)] dark:[filter:contrast(.8)_brightness(.95)_saturate(.8)]"
          style={{ left: area.left, top: area.top, width: area.width, height: area.height, opacity: strength }}
        />
      )}
      <svg
        aria-hidden="true"
        className="absolute inset-0 h-full w-full"
        fill="none"
        strokeLinejoin="round"
        strokeLinecap="round"
      >
        {area && map && <MapForms map={map} area={area} terrain={picture ? strength : 0} />}
        <path d={track} className="stroke-white dark:stroke-neutral-950" strokeOpacity={0.9} strokeWidth={6.5} />
        <path d={track} className="stroke-accent-DEFAULT" strokeWidth={3.25} />
        {start && <circle cx={start[0]} cy={start[1]} r={7} strokeWidth={3} className={POINT_CLASS} />}
        {labels.map(({ name, kind, x, y }) => (
          <text
            key={`${name} ${x} ${y}`}
            x={x}
            y={y}
            textAnchor="middle"
            dominantBaseline="central"
            paintOrder="stroke"
            strokeWidth={3.5}
            className={cn(
              'fill-[#4a4a46] stroke-[#f6f7f3] font-medium dark:fill-[#c3c3bd] dark:stroke-[#161716]',
              kind === 'city' ? 'text-[15px]' : 'text-[13px]',
            )}
          >
            {name}
          </text>
        ))}
        {profile && <path d={profile.ground} className="fill-white dark:fill-neutral-950" />}
        {profile && point && marked && (
          <>
            <circle cx={marked[0]} cy={marked[1]} r={7.5} strokeWidth={3} className={POINT_CLASS} />
            {point[3] !== null && (
              <circle cx={profile.x(point[2])} cy={profile.y(point[3])} r={5} strokeWidth={2} className={POINT_CLASS} />
            )}
          </>
        )}
      </svg>
      {/* The title below is the link for keyboard and screen reader. */}
      <Link to={href} tabIndex={-1} aria-hidden="true" draggable={false} className="absolute inset-0" />
      {profile && points.length > 0 && (
        <div
          {...slider}
          aria-label={t('dashboardPage.profile')}
          aria-valuetext={text(point ?? points[0])}
          style={{ height: profile.hitHeight }}
          className={SLIDER_CLASS}
        />
      )}
      {profile && point && (
        <PointLabel
          text={text(point)}
          x={profile.x(point[2])}
          y={point[3] === null ? size.height - 12 : profile.y(point[3])}
        />
      )}
      <PictureCredit map={map !== null} relief={picture !== null} />
    </div>
  )
}

/** The map in quiet colours, which step back where the terrain is shown. */
function MapForms({ map, area, terrain }: { map: AreaMap; area: PictureArea; terrain: number }) {
  const line = { vectorEffect: 'non-scaling-stroke' } as const
  const edge = 'stroke-[#d3cfc6] dark:stroke-[#1b1d1c]'
  const road = 'stroke-white dark:stroke-[#454441]'
  const roads = 1 - 0.62 * terrain
  return (
    <svg
      x={area.left}
      y={area.top}
      width={area.width}
      height={area.height}
      viewBox={`0 0 ${map.width} ${map.height}`}
      preserveAspectRatio="none"
    >
      <path d={map.forest} opacity={1 - 0.7 * terrain} className="fill-[#d2dfcb] dark:fill-[#1f2c24]" />
      <path d={map.built_up} opacity={1 - 0.45 * terrain} className="fill-[#e3dfd8] dark:fill-[#2a2927]" />
      <path d={map.water} className="fill-[#b5d2df] dark:fill-[#1c3645]" />
      <path d={map.river} strokeWidth={1.75} className="stroke-[#b5d2df] dark:stroke-[#1c3645]" {...line} />
      <g opacity={roads}>
        <path d={map.road} strokeWidth={3} className={edge} {...line} />
        <path d={map.road} strokeWidth={1.75} className={road} {...line} />
        <path d={map.main_road} strokeWidth={5} className={edge} {...line} />
        <path d={map.main_road} strokeWidth={3.5} className={road} {...line} />
      </g>
    </svg>
  )
}
