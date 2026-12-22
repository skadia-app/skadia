import { Fragment, type ReactNode, useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer, MapLayerCategory } from '@/api/mapLayers'
import { groupByCategory } from '@/lib/mapLayerCategory'

type GroupedLayer = Pick<MapLayer, 'category'>

interface MapLayerGroupsProps<Layer extends GroupedLayer> {
  layers: readonly Layer[]
  /** Shows a layer; its result needs a key. */
  children: (layer: Layer) => ReactNode
}

/** Buttons for layers in a row, with a line between two categories. A name would take the place of a button. */
export function MapLayerRow<Layer extends GroupedLayer>({ layers, children }: MapLayerGroupsProps<Layer>) {
  const { t } = useTranslation()
  return groupByCategory(layers).map((group, index) => {
    if (group.category === null) return <Fragment key="all">{group.layers.map(children)}</Fragment>
    const name = t(`mapLayers.categories.${group.category}`)
    return (
      <Fragment key={group.category}>
        {index > 0 && <span aria-hidden="true" className="mx-0.5 my-1 w-px shrink-0 self-stretch bg-neutral-400/60" />}
        {/* The row around it arranges the buttons, also when they need several lines. */}
        <div role="group" aria-label={name} title={name} className="contents">
          {group.layers.map(children)}
        </div>
      </Fragment>
    )
  })
}

export function CategoryHeading({ id, category }: { id: string; category: MapLayerCategory }) {
  const { t } = useTranslation()
  return (
    <p id={id} className="text-[10px] font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wider">
      {t(`mapLayers.categories.${category}`)}
    </p>
  )
}

/** Layers below each other, each category with its name. */
export function MapLayerSections<Layer extends GroupedLayer>({
  layers,
  headingClassName,
  children,
}: MapLayerGroupsProps<Layer> & { headingClassName: string }) {
  const id = useId()
  return groupByCategory(layers).map(({ category, layers: grouped }) =>
    category === null ? (
      <Fragment key="all">{grouped.map(children)}</Fragment>
    ) : (
      <div key={category} role="group" aria-labelledby={`${id}-${category}`}>
        <div className={headingClassName}>
          <CategoryHeading id={`${id}-${category}`} category={category} />
        </div>
        {grouped.map(children)}
      </div>
    ),
  )
}
