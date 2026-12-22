import { type ReactNode, useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer } from '@/api/mapLayers'
import { CategoryHeading } from '@/components/MapLayerGroups'
import { groupByCategory } from '@/lib/mapLayerCategory'
import { changedPositions, inOrder } from '@/lib/mapLayerPositions'

type ListedLayer = Pick<MapLayer, 'id' | 'sort_order' | 'name' | 'role' | 'category'>

/** Buttons for what can be moved among others; alone, it needs none. */
function MoveButtons({
  labels,
  index,
  count,
  isSorting,
  onMove,
}: {
  labels: { up: string; down: string }
  index: number
  count: number
  isSorting: boolean
  onMove: (step: -1 | 1) => void
}) {
  if (count < 2) return null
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
    <>
      {button(-1, labels.up, '▲')}
      {button(1, labels.down, '▼')}
    </>
  )
}

interface MapLayerListProps<Layer extends ListedLayer> {
  layers: readonly Layer[]
  /** While an order is saved, no other can be chosen. */
  isSorting: boolean
  onSort: (positions: Pick<MapLayer, 'id' | 'sort_order'>[]) => void
  /** What a layer shows beside the buttons. Where it is too wide for a row, its last part moves below. */
  children: (layer: Layer) => ReactNode
}

/**
 * The maps in the settings, base maps before overlays, with buttons that change
 * the order of the categories and of the maps within one. The two kinds have
 * their own orders: a move among the ones leaves the others alone.
 */
export default function MapLayerList<Layer extends ListedLayer>({ layers, ...props }: MapLayerListProps<Layer>) {
  const { t } = useTranslation()
  const id = useId()
  const kinds = (['base', 'overlay'] as const)
    .map(role => ({ role, layers: layers.filter(layer => layer.role === role) }))
    .filter(kind => kind.layers.length > 0)
  if (kinds.length < 2) return <CategorizedLayers layers={layers} {...props} />
  return (
    <div className="space-y-6">
      {kinds.map(kind => (
        <section key={kind.role} aria-labelledby={`${id}-${kind.role}`} className="space-y-3">
          <h4 id={`${id}-${kind.role}`} className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t(`mapLayers.roles.${kind.role}`)}
          </h4>
          <CategorizedLayers layers={kind.layers} {...props} />
        </section>
      ))}
    </div>
  )
}

function CategorizedLayers<Layer extends ListedLayer>({
  layers,
  isSorting,
  onSort,
  children,
}: MapLayerListProps<Layer>) {
  const { t } = useTranslation()
  const id = useId()
  const ordered = inOrder(layers)
  const groups = groupByCategory(ordered)
  // Only what is moved gets another place among the others, which may be switched
  // off or listed elsewhere without them.
  const exchange = (a: Layer, b: Layer) =>
    onSort(changedPositions(ordered.map(layer => (layer === a ? b : layer === b ? a : layer))))
  const putBefore = (upper: Layer[], lower: Layer[]) => {
    const others = ordered.filter(layer => !lower.includes(layer))
    others.splice(others.indexOf(upper[0]), 0, ...lower)
    onSort(changedPositions(others))
  }
  return (
    <div className="space-y-4">
      {groups.map(({ category, layers: grouped }, place) => {
        const name = category && t(`mapLayers.categories.${category}`)
        return (
          <div key={category ?? 'all'} className="space-y-1.5">
            {category && (
              <div className="flex items-center gap-1.5">
                <CategoryHeading id={`${id}-${category}`} category={category} />
                <MoveButtons
                  labels={{
                    up: t('mapLayers.order.groupUp', { name }),
                    down: t('mapLayers.order.groupDown', { name }),
                  }}
                  index={place}
                  count={groups.length}
                  isSorting={isSorting}
                  onMove={step => {
                    const upper = Math.min(place, place + step)
                    putBefore(groups[upper].layers, groups[upper + 1].layers)
                  }}
                />
              </div>
            )}
            <ul className="space-y-2" aria-labelledby={category ? `${id}-${category}` : undefined}>
              {grouped.map((layer, index) => (
                <li
                  key={layer.id}
                  className="flex flex-wrap items-center gap-2 rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-2"
                >
                  <div className="flex flex-col gap-0.5 shrink-0 empty:hidden">
                    <MoveButtons
                      labels={{
                        up: t('mapLayers.order.up', { name: layer.name }),
                        down: t('mapLayers.order.down', { name: layer.name }),
                      }}
                      index={index}
                      count={grouped.length}
                      isSorting={isSorting}
                      onMove={step => exchange(layer, grouped[index + step])}
                    />
                  </div>
                  {children(layer)}
                </li>
              ))}
            </ul>
          </div>
        )
      })}
    </div>
  )
}
