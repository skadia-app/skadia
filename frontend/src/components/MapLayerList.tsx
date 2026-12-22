import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer } from '@/api/mapLayers'
import { changedPositions, inOrder } from '@/lib/mapLayerPositions'

type ListedLayer = Pick<MapLayer, 'id' | 'sort_order' | 'name'>

/** The entries with the one at `index` a step further up or down. */
function moved<Entry>(entries: readonly Entry[], index: number, step: -1 | 1): Entry[] {
  const result = [...entries]
  result.splice(index + step, 0, ...result.splice(index, 1))
  return result
}

function MoveButtons({
  name,
  index,
  count,
  isSorting,
  onMove,
}: {
  name: string
  index: number
  count: number
  isSorting: boolean
  onMove: (step: -1 | 1) => void
}) {
  const { t } = useTranslation()
  const button = (step: -1 | 1, label: string, sign: string) => {
    // Not `disabled`: a button that moved its layer keeps the focus.
    const blocked = isSorting || index + step < 0 || index + step >= count
    return (
      <button
        type="button"
        aria-disabled={blocked}
        onClick={() => {
          if (!blocked) onMove(step)
        }}
        aria-label={label}
        className="p-0.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 aria-disabled:opacity-30 aria-disabled:cursor-not-allowed cursor-pointer"
      >
        {sign}
      </button>
    )
  }
  return (
    <div className="flex flex-col gap-0.5 shrink-0">
      {button(-1, t('mapLayers.order.up', { name }), '▲')}
      {button(1, t('mapLayers.order.down', { name }), '▼')}
    </div>
  )
}

interface MapLayerListProps<Layer extends ListedLayer> {
  layers: readonly Layer[]
  /** While an order is saved, no other can be chosen. */
  isSorting: boolean
  onSort: (positions: Pick<MapLayer, 'id' | 'sort_order'>[]) => void
  children: (layer: Layer) => ReactNode
}

/** The maps in the settings with buttons that change their order. */
export default function MapLayerList<Layer extends ListedLayer>({
  layers,
  isSorting,
  onSort,
  children,
}: MapLayerListProps<Layer>) {
  const ordered = inOrder(layers)
  return (
    <ul className="space-y-2">
      {ordered.map((layer, index) => (
        <li
          key={layer.id}
          className="flex items-center gap-2 rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-2"
        >
          <MoveButtons
            name={layer.name}
            index={index}
            count={ordered.length}
            isSorting={isSorting}
            onMove={step => onSort(changedPositions(moved(ordered, index, step)))}
          />
          {children(layer)}
        </li>
      ))}
    </ul>
  )
}
