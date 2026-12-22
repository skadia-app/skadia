import { useTranslation } from 'react-i18next'
import { NumberField } from '@/components/ui/NumberField'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import { MAX_ZOOM_LIMIT } from '@/lib/tileTemplate'

interface MapZoomFieldsProps {
  /** Start of the element ids. */
  id: string
  form: Pick<MapLayerForm, 'min_zoom' | 'max_zoom'>
  invalid: boolean
  onChange: (update: { min_zoom: string } | { max_zoom: string }) => void
}

/** Zoom limits of a map layer form. */
export default function MapZoomFields({ id, form, invalid, onChange }: MapZoomFieldsProps) {
  const { t } = useTranslation()
  const shared = { min: 0, max: MAX_ZOOM_LIMIT, invalid, describedBy: `${id}-zoom-error` }
  return (
    <div>
      <div className="flex gap-3">
        <NumberField
          id={`${id}-min-zoom`}
          label={t('mapLayers.zoom.min')}
          value={form.min_zoom}
          onChange={min_zoom => onChange({ min_zoom })}
          {...shared}
        />
        <NumberField
          id={`${id}-max-zoom`}
          label={t('mapLayers.zoom.max')}
          value={form.max_zoom}
          onChange={max_zoom => onChange({ max_zoom })}
          {...shared}
        />
      </div>
      <p id={`${id}-zoom-error`} role="status" className="mt-1 empty:mt-0 text-xs text-red-500 dark:text-red-400">
        {invalid && t('mapLayers.saveErrors.invalid_zoom_range')}
      </p>
    </div>
  )
}
