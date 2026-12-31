import type React from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { ArrowLeft, ArrowUpRight, GripHorizontal, MapPin, Maximize2, Play, X } from 'lucide-react'
import type { TrackPreviewItem } from '@/api/heatmap'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import { SportIcon } from '@/components/SportIcon'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { activityFacts, activityPlaceText } from '@/lib/activityFacts'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDateTime } from '@/lib/format'
import { defaultSportColor, type SportRef } from '@/lib/sportColors'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { getTagBadgeStyle } from '@/lib/tagUtils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { PreviewData } from './TrackPreviewRow'

export interface TrackPreviewCardProps {
  item: PreviewData & Partial<Pick<TrackPreviewItem, 'tags' | 'photo_count'>>
  zoomLabel?: string
  onOpenActivity?: () => void
  metadata?: React.ReactNode
  subtitle?: React.ReactNode
  measurements?: string[] | React.ReactElement
  getSportColor?: (sport: SportRef) => string
  standalone?: boolean
  onDragStart?: (e: React.PointerEvent<HTMLElement>) => void
  onClose?: () => void
  onZoomToTrack?: (bbox: [number, number, number, number]) => void
  onBackToList?: () => void
}

function ActivityLink({
  item,
  onOpenActivity,
  children,
  className,
}: Pick<TrackPreviewCardProps, 'item' | 'onOpenActivity'> & { children: React.ReactNode; className: string }) {
  return onOpenActivity ? (
    <button
      type="button"
      className={`text-left cursor-pointer focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${className}`}
      onClick={onOpenActivity}
    >
      {children}
    </button>
  ) : (
    <Link to={`/activities/${item.id}`} className={className}>
      {children}
    </Link>
  )
}

export function PreviewBack({ onClick }: { onClick: () => void }) {
  const { t } = useTranslation()
  return (
    <div className="px-3 py-1.5 border-b border-neutral-200/80 dark:border-neutral-800 bg-neutral-50/60 dark:bg-neutral-900/60">
      <button
        type="button"
        onClick={onClick}
        className="inline-flex items-center gap-1 text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-white cursor-pointer"
      >
        <ArrowLeft className="w-3.5 h-3.5" />
        <span>{t('map.trackInspector.backToList')}</span>
      </button>
    </div>
  )
}

function PreviewPhoto({ item }: Pick<TrackPreviewCardProps, 'item'>) {
  const { t } = useTranslation()
  if (!item.first_photo) return null
  return (
    <div className="h-36 w-full bg-neutral-100 dark:bg-neutral-800 relative overflow-hidden">
      <AuthenticatedImage
        key={item.first_photo.id}
        src={item.first_photo.is_video ? item.first_photo.thumb_url : item.first_photo.preview_url}
        fallbackSrc={item.first_photo.thumb_url}
        alt=""
        className="w-full h-full object-cover"
      />
      {item.first_photo.is_video && (
        <span
          className="absolute top-2 left-2 inline-flex items-center justify-center w-6 h-6 rounded-full bg-black/60 text-white"
          aria-hidden="true"
        >
          <Play className="w-3.5 h-3.5 fill-current" />
        </span>
      )}
      {item.photo_count != null && item.photo_count > 1 && (
        <span className="absolute bottom-2 right-2 px-1.5 py-0.5 rounded-full bg-black/65 text-white text-[11px] font-medium tabular-nums">
          {t('map.trackInspector.photoCounter', { count: item.photo_count })}
        </span>
      )}
    </div>
  )
}

const MAX_VISIBLE_TAGS = 5

/**
 * Rich preview card for a single activity track in the map Track Inspector.
 * Supports standalone floating mode (single-hit), adjacent desktop hover/pinned
 * mode, and embedded narrow-viewport mode with a back-to-list control.
 */
export function TrackPreviewCard({
  item,
  onOpenActivity,
  metadata,
  subtitle,
  measurements,
  zoomLabel,
  getSportColor = defaultSportColor,
  standalone = false,
  onDragStart,
  onClose,
  onZoomToTrack,
  onBackToList,
}: TrackPreviewCardProps) {
  const { t, i18n } = useTranslation()
  const unitFormatters = useUnitFormatters()

  const language = supportedLanguageFrom(i18n.language)
  const color = getSportColor(item)
  const title = displayActivityTitle(item, t('activities.row.noTitle'))
  const sportLabel = sportDetailLabel(item.sport_type, item.sub_type, language)
  const dateTimeLabel = fmtDateTime(item.started_at, item.timezone, unitFormatters.options.locale)

  const place = activityPlaceText(item)
  const facts = activityFacts(item, unitFormatters)

  const metrics = measurements ?? facts.main
  const tags = item.tags ?? []
  const visibleTags = tags.slice(0, MAX_VISIBLE_TAGS)
  const overflowTagCount = tags.length - visibleTags.length
  const embeddedBackAction = !standalone && onBackToList

  const containerClass = embeddedBackAction
    ? 'w-full overflow-hidden'
    : 'w-[296px] max-w-[calc(100vw-24px)] rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl overflow-hidden'

  return (
    <div className={containerClass} data-testid="track-preview-card">
      {standalone && (
        <div className="flex items-center justify-between gap-2 px-2.5 py-1.5 border-b border-neutral-200/80 dark:border-neutral-800 bg-neutral-50/70 dark:bg-neutral-900/70">
          <div className="flex items-center gap-1.5 min-w-0">
            <button
              type="button"
              onPointerDown={onDragStart}
              aria-label={t('map.trackInspector.dragToMove')}
              title={t('map.trackInspector.dragToMove')}
              className="p-1 -ml-1 rounded text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-grab active:cursor-grabbing touch-none"
            >
              <GripHorizontal className="w-4 h-4" />
            </button>
            {onBackToList && (
              <button
                type="button"
                onClick={onBackToList}
                className="inline-flex items-center gap-1 text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-white cursor-pointer"
              >
                <ArrowLeft className="w-3.5 h-3.5" />
                <span>{t('map.trackInspector.backToList')}</span>
              </button>
            )}
          </div>
          {onClose && (
            <button
              type="button"
              onClick={onClose}
              aria-label={t('map.trackInspector.close')}
              title={t('map.trackInspector.close')}
              className="p-1 rounded-md text-neutral-400 hover:text-neutral-700 hover:bg-neutral-200/60 dark:hover:text-neutral-200 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <X className="w-4 h-4" />
            </button>
          )}
        </div>
      )}

      {embeddedBackAction && <PreviewBack onClick={embeddedBackAction} />}

      <PreviewPhoto item={item} />

      <div className="p-3 space-y-2.5">
        <div className="flex items-start gap-2.5">
          <span
            className="mt-0.5 flex items-center justify-center w-7 h-7 rounded-lg shrink-0 bg-neutral-100 dark:bg-neutral-800"
            style={{ color }}
          >
            <SportIcon
              sport={item.sport_type}
              subType={item.sub_type}
              isElectric={item.is_electric}
              className="w-4 h-4"
            />
          </span>
          <div className="min-w-0 flex-1">
            <ActivityLink
              item={item}
              onOpenActivity={onOpenActivity}
              className="block text-sm font-semibold text-neutral-900 dark:text-neutral-100 hover:text-accent-DEFAULT dark:hover:text-accent-400 leading-snug line-clamp-2 transition-colors"
            >
              {title}
            </ActivityLink>
            {metadata ?? (
              <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400 truncate">
                {sportLabel} · {dateTimeLabel}
              </p>
            )}
            {subtitle}
          </div>
        </div>

        {place && (
          <p className="flex items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-400 min-w-0">
            <MapPin className="w-3.5 h-3.5 shrink-0 text-neutral-400 dark:text-neutral-500" />
            <span className="truncate">{place}</span>
          </p>
        )}

        <div className="pt-1.5 border-t border-neutral-100 dark:border-neutral-800 space-y-1.5">
          <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
            {Array.isArray(metrics)
              ? metrics.map((fact, index) => <span key={`${index}-${fact}`}>{fact}</span>)
              : metrics}
          </div>

          {facts.averages.length > 0 && (
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-neutral-600 dark:text-neutral-400 tabular-nums">
              {facts.averages.map((metric, idx) => (
                <span key={metric}>
                  {idx > 0 && <span className="mr-2.5 text-neutral-300 dark:text-neutral-700">·</span>}
                  {metric}
                </span>
              ))}
            </div>
          )}
        </div>

        {visibleTags.length > 0 && (
          <div className="flex flex-wrap items-center gap-1">
            {visibleTags.map(tag => (
              <span
                key={tag.id}
                style={getTagBadgeStyle(tag.color)}
                className="inline-flex items-center px-1.5 py-0.5 rounded-full text-[11px] font-medium leading-tight max-w-[120px] truncate"
              >
                {tag.name}
              </span>
            ))}
            {overflowTagCount > 0 && (
              <span className="inline-flex items-center px-1.5 py-0.5 rounded-full text-[11px] font-medium bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300">
                +{overflowTagCount}
              </span>
            )}
          </div>
        )}

        <PreviewActions
          item={item}
          onZoomToTrack={onZoomToTrack}
          onOpenActivity={onOpenActivity}
          zoomLabel={zoomLabel}
        />
      </div>
    </div>
  )
}

function PreviewActions({
  item,
  onZoomToTrack,
  onOpenActivity,
  zoomLabel,
}: Pick<TrackPreviewCardProps, 'item' | 'onZoomToTrack' | 'onOpenActivity' | 'zoomLabel'>) {
  const { t } = useTranslation()
  const { bbox } = item
  return (
    <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800 flex items-center justify-between gap-2">
      {bbox ? (
        <button
          type="button"
          onClick={() => onZoomToTrack?.(bbox)}
          className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs font-medium text-neutral-700 dark:text-neutral-200 bg-neutral-100 hover:bg-neutral-200 dark:bg-neutral-800 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
        >
          <Maximize2 className="w-3.5 h-3.5" />
          <span>{zoomLabel ?? t('map.trackInspector.zoomToTrack')}</span>
        </button>
      ) : (
        <span />
      )}
      <ActivityLink
        item={item}
        onOpenActivity={onOpenActivity}
        className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg text-xs font-medium text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors"
      >
        <span>{t('map.trackInspector.openActivity')}</span>
        <ArrowUpRight className="w-3.5 h-3.5" />
      </ActivityLink>
    </div>
  )
}
