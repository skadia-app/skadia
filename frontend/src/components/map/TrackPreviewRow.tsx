import type { ComponentPropsWithRef, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Pin } from 'lucide-react'
import type { TrackPreviewItem } from '@/api/heatmap'
import { SportIcon } from '@/components/SportIcon'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDateCompact, fmtDuration } from '@/lib/format'
import { useUnitFormatters, type UnitFormatters } from '@/lib/useUnitFormatters'

// A timed section has the same header and sport as a track, without the
// recording metadata, tags or photos of a whole activity.
export type PreviewData = Omit<
  TrackPreviewItem,
  'is_indoor' | 'is_virtual' | 'has_gps' | 'track_ids' | 'tags' | 'photo_count'
>

export function trackMeasurements(item: PreviewData, units: UnitFormatters) {
  return [
    units.formatDistance(item.distance_m),
    item.elevation_gain_m === 0 ? units.formatElevation(0) : units.formatElevationGain(item.elevation_gain_m),
    fmtDuration(item.moving_time_s ?? item.elapsed_time_s, 'human'),
  ].filter((value): value is string => value !== null)
}

interface Props extends ComponentPropsWithRef<'button'> {
  item: PreviewData
  measurements?: ReactNode
  color: string
  pinned: boolean
  hovered: boolean
  subtitle?: ReactNode
}

export function TrackPreviewRow({ item, color, pinned, hovered, subtitle, measurements, ...button }: Props) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const title = displayActivityTitle(item, t('activities.row.noTitle'))
  const dateLabel = fmtDateCompact(item.started_at, item.timezone, unitFormatters.options.locale)
  const cityLabel = item.start_city
    ? item.end_city && item.end_city !== item.start_city
      ? `${item.start_city} → ${item.end_city}`
      : item.start_city
    : null

  return (
    <button
      {...button}
      type="button"
      aria-pressed={pinned}
      className={`w-full text-left flex items-stretch gap-2.5 pr-3 py-2 cursor-pointer select-none transition-colors focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT ${
        pinned
          ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
          : hovered
            ? 'bg-neutral-100/90 dark:bg-neutral-800/80'
            : 'hover:bg-neutral-50 dark:hover:bg-neutral-800/50'
      }`}
    >
      <span className="w-1 shrink-0 rounded-r-full my-0.5" style={{ backgroundColor: color }} aria-hidden="true" />
      <span
        className="mt-0.5 flex items-center justify-center w-6 h-6 rounded-md shrink-0 bg-neutral-100 dark:bg-neutral-800"
        style={{ color }}
      >
        <SportIcon
          sport={item.sport_type}
          subType={item.sub_type}
          isElectric={item.is_electric}
          className="w-3.5 h-3.5"
        />
      </span>
      <span className="min-w-0 flex-1 space-y-0.5">
        <span className="flex items-center justify-between gap-2">
          <span className="text-xs font-semibold text-neutral-900 dark:text-neutral-100 truncate">{title}</span>
          <span className="flex items-center gap-1 shrink-0 text-[11px] text-neutral-500 dark:text-neutral-400 tabular-nums">
            {pinned && (
              <Pin className="w-3 h-3 text-accent-DEFAULT shrink-0" aria-label={t('map.trackInspector.pinned')} />
            )}
            <span>{dateLabel}</span>
          </span>
        </span>
        {measurements ?? (
          <span className="block text-[11px] text-neutral-500 dark:text-neutral-400 truncate tabular-nums">
            {trackMeasurements(item, unitFormatters).join(' · ')}
            {cityLabel ? ` · ${cityLabel}` : ''}
          </span>
        )}
        {subtitle}
      </span>
    </button>
  )
}
