import { useTranslation } from 'react-i18next'
import { User } from 'lucide-react'
import type { MapLayer } from '@/api/mapLayers'
import { displayMapLayerName, mapLayerPickerText } from '@/lib/i18nDisplay'
import { isOwnMapLayer } from '@/lib/userMapLayer'

/**
 * Name of a map inside a picker button. The user's own maps carry a small
 * person symbol and are announced as such.
 */
export function MapLayerLabel({ layer }: { layer: MapLayer }) {
  const { t } = useTranslation()
  const name = displayMapLayerName(layer, t)
  if (!isOwnMapLayer(layer)) return <>{name}</>
  const description = mapLayerPickerText(layer, t)
  return (
    <span className="relative inline-flex max-w-full items-center gap-1" title={description}>
      <User className="w-3 h-3 flex-shrink-0 opacity-70" aria-hidden="true" />
      <span aria-hidden="true" className="min-w-0 overflow-hidden text-ellipsis">
        {name}
      </span>
      <span className="sr-only">{description}</span>
    </span>
  )
}
