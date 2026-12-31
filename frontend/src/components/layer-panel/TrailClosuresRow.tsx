import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { NoticeSourceStatus } from '@/api/geoNotices'
import { NoticeCredit } from '@/components/map/NoticeCredit'
import { useGeoNoticeStatus } from '@/hooks/useGeoNoticeStatus'
import { fmtDateTime } from '@/lib/format'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { LayerNote } from './LayerNote'
import { LayerCheckbox, LayerRow } from './LayerRow'
import type { RowDragProps } from './useLayerDrag'

/** What is missing from a source at the moment. */
function SourceNotes({ source }: { source: NoticeSourceStatus }) {
  const { t } = useTranslation()
  return (
    <>
      {source.last_success === null ? (
        <p>{t('map.closures.neverLoaded')}</p>
      ) : (
        source.stale && <p>{t('map.closures.stale', { date: fmtDateTime(source.last_success) })}</p>
      )}
      {source.unlicensed > 0 && <p>{t('map.closures.unlicensed', { count: source.unlicensed })}</p>}
    </>
  )
}

export function TrailClosuresRow({
  drag,
  overlayState,
  onOverlayChange,
  label,
}: {
  drag: RowDragProps
  overlayState: MapOverlayState
  onOverlayChange: (key: keyof MapOverlayState, value: boolean) => void
  label: string
}) {
  const [expanded, setExpanded] = useState(false)
  const { t } = useTranslation()
  const { data: status, isError } = useGeoNoticeStatus(overlayState.showTrailClosures || expanded)
  const sources = status?.sources ?? []

  return (
    <div>
      <LayerRow
        drag={drag}
        checked={overlayState.showTrailClosures}
        onChange={v => onOverlayChange('showTrailClosures', v)}
        label={label}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {(overlayState.showTrailClosures || expanded) && (
        <LayerNote>
          {isError && <p>{t('map.closures.statusFailed')}</p>}
          {sources.map(source => (
            <SourceNotes key={source.key} source={source} />
          ))}
        </LayerNote>
      )}
      {expanded && (
        <div className="ml-9 mr-2 mb-1 space-y-1.5 border-l border-neutral-200 py-1 pl-3 text-[11px] text-neutral-600 dark:border-neutral-700 dark:text-neutral-300">
          <label className="flex items-center gap-2 cursor-pointer">
            <LayerCheckbox
              checked={overlayState.showClimbingClosures}
              onChange={v => onOverlayChange('showClimbingClosures', v)}
            />
            <span>{t('map.closures.climbing')}</span>
          </label>
          <p>{t('map.closures.noGuarantee')}</p>
          {sources.map(({ key, name, url, credits }) => (
            <div key={key}>
              <p>
                {t('map.closures.sourcesOf')}{' '}
                <a href={url} target="_blank" rel="noopener noreferrer" className="text-accent-DEFAULT hover:underline">
                  {name}
                </a>
              </p>
              <ul className="mt-1 max-h-32 space-y-1 overflow-y-auto [overflow-wrap:anywhere]">
                {credits.map(credit => (
                  <li key={`${credit.author.name} ${credit.license.name}`}>
                    <NoticeCredit credit={credit} source={{ name, url }} />
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
