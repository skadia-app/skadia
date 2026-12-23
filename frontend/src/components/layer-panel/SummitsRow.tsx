import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { LayerCheckbox, LayerRow } from './LayerRow'
import type { RowDragProps } from './useLayerDrag'

export function SummitsRow({
  drag,
  overlayState,
  onOverlayChange,
  label,
  tooFarOut,
}: {
  drag: RowDragProps
  overlayState: MapOverlayState
  onOverlayChange: (key: keyof MapOverlayState, value: boolean) => void
  label: string
  tooFarOut: boolean
}) {
  const [expanded, setExpanded] = useState(false)
  const navigate = useNavigate()
  const { t } = useTranslation()

  return (
    <div>
      <LayerRow
        drag={drag}
        checked={overlayState.showSummits}
        onChange={v => onOverlayChange('showSummits', v)}
        label={label}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
        tooFarOut={tooFarOut}
      />
      {expanded && (
        <div className="ml-9 mr-2 mb-1 border-l border-neutral-200 dark:border-neutral-700 pl-3 py-1 space-y-1">
          {overlayState.showSummits && (
            <label className="flex items-center gap-2 text-[11px] cursor-pointer text-neutral-600 dark:text-neutral-300">
              <LayerCheckbox
                checked={overlayState.summitsOnlyVisited}
                onChange={v => onOverlayChange('summitsOnlyVisited', v)}
              />
              <span>{t('map.layers.summits.onlyVisited')}</span>
            </label>
          )}
          <button
            onClick={() => navigate('/map/summits')}
            className="text-[11px] text-neutral-600 dark:text-neutral-300 hover:text-accent-DEFAULT hover:underline cursor-pointer"
          >
            {t('map.layers.summits.openCollection')}
          </button>
        </div>
      )}
    </div>
  )
}
