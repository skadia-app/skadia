import { useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { PulsePoint } from '@/api/activities'
import { fmtNumber } from '@/lib/format'
import { cn } from '@/lib/utils'
import { POINT_CLASS, PointLabel, SLIDER_CLASS } from './PointLabel'
import { pulseView } from './pulseView'
import { useElementSize } from './useElementSize'
import { useScrub } from './useScrub'

/** The heart rate over the time of an activity without a track. */
export function PulseChart({ pulse, className }: { pulse: PulsePoint[][]; className: string }) {
  const { t } = useTranslation()
  const frame = useRef<HTMLDivElement>(null)
  const size = useElementSize(frame)
  const view = useMemo(() => pulseView(pulse, size), [pulse, size])
  const points = useMemo(() => pulse.flat(), [pulse])
  const { point, frame: pointer, slider } = useScrub(points, at => at[0], points.at(-1)?.[0] ?? 0)
  const minutes = (value: number) => fmtNumber(value, { style: 'unit', unit: 'minute', unitDisplay: 'short' })
  const text = ([second, rate]: PulsePoint) =>
    t('dashboardPage.pulsePoint', { rate, time: minutes(Math.round(second / 60)) })

  return (
    <div ref={frame} className={cn('relative touch-pan-y overflow-hidden', className)} {...pointer}>
      {view && (
        <svg
          aria-hidden="true"
          className="absolute inset-0 h-full w-full"
          fill="none"
          strokeLinejoin="round"
          strokeLinecap="round"
        >
          {view.rates.map(rate => (
            <path
              key={rate}
              d={`M0 ${view.y(rate).toFixed(1)}H${size.width}`}
              className="stroke-neutral-200 dark:stroke-neutral-800"
            />
          ))}
          <path d={view.ground} className="fill-accent-DEFAULT" fillOpacity={0.1} />
          <path d={view.line} className="stroke-accent-DEFAULT" strokeWidth={2.25} />
          {view.dots.map(([x, y]) => (
            <circle key={x} cx={x} cy={y} r={3} className="fill-accent-DEFAULT" />
          ))}
          <g
            className="fill-neutral-600 stroke-white text-[12px] tabular-nums dark:fill-neutral-400 dark:stroke-neutral-950"
            paintOrder="stroke"
            strokeWidth={4}
          >
            {view.rates.map(rate => (
              <text key={rate} x={0} y={view.y(rate) - 6}>
                {rate}
              </text>
            ))}
            {view.minutes.map(minute => (
              <text key={minute} x={view.x(minute * 60)} y={size.height - 6} textAnchor="middle">
                {minutes(minute)}
              </text>
            ))}
          </g>
          {point && (
            <circle cx={view.x(point[0])} cy={view.y(point[1])} r={6} strokeWidth={2.5} className={POINT_CLASS} />
          )}
        </svg>
      )}
      {view && (
        <div
          {...slider}
          aria-label={t('dashboardPage.pulseCurve')}
          aria-valuetext={text(point ?? points[0])}
          className={cn(SLIDER_CLASS, 'top-0')}
        />
      )}
      {view && point && <PointLabel text={text(point)} x={view.x(point[0])} y={view.y(point[1])} />}
    </div>
  )
}
