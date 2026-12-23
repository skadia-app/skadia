import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { CoverageCompositeState, CoverageOverlayState } from '@/hooks/useCoverageOverlays'
import type { CoverageGroup } from '@/lib/coverageLayers'
import { LayerCheckbox, LayerRow, OpacityRow } from './LayerRow'
import type { RowDragProps } from './useLayerDrag'

export function CoverageRow({
  drag,
  group,
  state,
  onUpdate,
  onToggleLayer,
  tooFarOut,
}: {
  drag: RowDragProps
  group: CoverageGroup
  state: CoverageCompositeState
  onUpdate: (key: keyof CoverageOverlayState, update: Partial<CoverageCompositeState>) => void
  onToggleLayer: (composite: keyof CoverageOverlayState, layer: string, enabled: boolean) => void
  tooFarOut: boolean
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const toggles = group.sublayers.flatMap(({ toggle }) => toggle ?? [])
  const enabledSublayerCount = toggles.filter(({ key }) => state.layers[key] ?? true).length
  const sublabelId = useId()

  return (
    <div>
      <LayerRow
        drag={drag}
        dot={group.dot}
        checked={state.enabled}
        onChange={v => onUpdate(group.key, { enabled: v })}
        label={
          <>
            {t(group.labelKey)}
            {toggles.length > 0 && (
              <span className="ml-1.5 text-neutral-400 dark:text-neutral-500 tabular-nums">
                ({enabledSublayerCount}/{toggles.length})
              </span>
            )}
          </>
        }
        opacity={state.opacity}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
        tooFarOut={tooFarOut}
      />
      {expanded && (
        <div className="mb-1">
          <OpacityRow
            value={state.opacity}
            onChange={v => onUpdate(group.key, { opacity: v })}
            labelId={sublabelId}
            disabled={!state.enabled}
          />
          {toggles.length > 0 && (
            <div className="ml-9 mr-2 border-l border-neutral-200 dark:border-neutral-700 pl-3 py-1 space-y-1">
              {toggles.map(({ key, labelKey }) => (
                <label
                  key={key}
                  className="flex items-center gap-2 text-[11px] cursor-pointer text-neutral-600 dark:text-neutral-300"
                >
                  <LayerCheckbox
                    checked={state.layers[key] ?? true}
                    onChange={v => onToggleLayer(group.key, key, v)}
                    disabled={!state.enabled}
                  />
                  <span>{t(labelKey)}</span>
                </label>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
