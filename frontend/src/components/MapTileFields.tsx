import { useTranslation } from 'react-i18next'
import { NumberField } from '@/components/ui/NumberField'
import { AREA_FIELDS, MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { formArea, type MapLayerForm } from '@/lib/mapLayerForm'

const INPUT_CLASS =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT'

interface MapTileFieldsProps {
  /** Start of the element ids. */
  id: string
  form: MapLayerForm
  onChange: (update: Partial<Omit<MapLayerForm, 'source_kind'>>) => void
}

/** Size of the tile images and the area a map covers, for both layer forms. */
export default function MapTileFields({ id, form, onChange }: MapTileFieldsProps) {
  const { t } = useTranslation()
  const { problem } = formArea(form)
  return (
    <>
      <div className="space-y-1">
        <label htmlFor={`${id}-tile-size`} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('mapLayers.tileSize.label')}
        </label>
        <select
          id={`${id}-tile-size`}
          value={form.tile_size}
          onChange={e => onChange({ tile_size: Number(e.target.value) })}
          aria-describedby={`${id}-tile-size-hint`}
          className={INPUT_CLASS}
        >
          <option value={256}>{t('mapLayers.tileSize.pixels', { size: 256 })}</option>
          <option value={512}>{t('mapLayers.tileSize.pixels', { size: 512 })}</option>
        </select>
        <p id={`${id}-tile-size-hint`} className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('mapLayers.tileSize.hint')}
        </p>
      </div>

      <fieldset className="space-y-1" aria-describedby={`${id}-area-hint`}>
        <legend className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('mapLayers.area.label')}
        </legend>
        <p id={`${id}-area-hint`} className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('mapLayers.area.hint')}
        </p>
        <div className="grid grid-cols-2 gap-3">
          {AREA_FIELDS.map((field, i) => {
            const limit = i % 2 === 0 ? MAX_LONGITUDE : MAX_LATITUDE
            return (
              <NumberField
                key={field}
                id={`${id}-${field}`}
                label={t(`mapLayers.area.${field}`)}
                value={form[field]}
                min={-limit}
                max={limit}
                step="any"
                invalid={problem === 'invalid'}
                describedBy={`${id}-area-problem`}
                onChange={value => onChange({ [field]: value })}
              />
            )
          })}
        </div>
        <p
          id={`${id}-area-problem`}
          role="status"
          className={
            problem === 'invalid'
              ? 'text-xs text-red-500 dark:text-red-400'
              : 'text-xs text-neutral-500 dark:text-neutral-400'
          }
        >
          {problem && t(`mapLayers.area.${problem}`)}
        </p>
      </fieldset>
    </>
  )
}
