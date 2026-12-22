import { useTranslation } from 'react-i18next'
import type { MapLayerCategory } from '@/api/mapLayers'
import { MAP_LAYER_CATEGORIES } from '@/lib/mapLayerCategory'
import type { MapLayerForm } from '@/lib/mapLayerForm'

interface MapCategoryFieldProps {
  id: string
  form: MapLayerForm
  onChange: (update: Pick<MapLayerForm, 'category'>) => void
}

/** The category under which a layer is listed. */
export default function MapCategoryField({ id, form, onChange }: MapCategoryFieldProps) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {t('mapLayers.category.label')}
      </label>
      <select
        id={id}
        value={form.category}
        onChange={e => onChange({ category: e.target.value as MapLayerCategory })}
        aria-describedby={`${id}-hint`}
        className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
      >
        {MAP_LAYER_CATEGORIES.map(category => (
          <option key={category} value={category}>
            {t(`mapLayers.categories.${category}`)}
          </option>
        ))}
      </select>
      <p id={`${id}-hint`} className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('mapLayers.category.hint')}
      </p>
    </div>
  )
}
