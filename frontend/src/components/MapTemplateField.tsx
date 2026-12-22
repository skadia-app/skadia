import { useTranslation } from 'react-i18next'
import { useShownMapArea } from '@/hooks/useShownMapArea'
import { areasOverlap, layerArea } from '@/lib/mapLayerArea'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import {
  findMapLayerTemplate,
  MAP_LAYER_TEMPLATES,
  type MapLayerTemplate,
  mapLayerTemplateForm,
  mapLayerTemplateNote,
} from '@/lib/mapLayerTemplates'
import { formatDateOnly } from '@/lib/taskLabels'

/** The templates of each region and category, in the order of the catalog. */
function groups(templates: readonly MapLayerTemplate[]): MapLayerTemplate[][] {
  const found = new Map<string, MapLayerTemplate[]>()
  for (const template of templates) {
    const key = `${template.region}/${template.category}`
    found.set(key, [...(found.get(key) ?? []), template])
  }
  return [...found.values()]
}

const LINK_CLASS = 'text-accent-DEFAULT hover:underline'

interface MapTemplateFieldProps {
  id: string
  form: MapLayerForm
  onChange: (update: MapLayerForm<'raster_tiles'>) => void
}

/**
 * Fills the form of a new layer with the settings of an official map service.
 * Offers those for the section the main map showed last: a service covers one
 * region, and the list is of no use elsewhere.
 */
export default function MapTemplateField({ id, form, onChange }: MapTemplateFieldProps) {
  const { t } = useTranslation()
  // Read from the form: after the address is changed it is no longer this map.
  const chosen = findMapLayerTemplate(form)
  const note = chosen && mapLayerTemplateNote(chosen, 'full')
  const area = useShownMapArea()
  const offered = MAP_LAYER_TEMPLATES.filter(
    template => template === chosen || (area && areasOverlap(area, layerArea(template.layer)!)),
  )
  if (area && offered.length === 0) {
    return <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('mapLayerTemplates.noneHere')}</p>
  }

  return (
    <div className="space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {t('mapLayerTemplates.label')}
      </label>
      <select
        id={id}
        value={chosen?.id ?? ''}
        disabled={offered.length === 0}
        onChange={e => {
          const template = MAP_LAYER_TEMPLATES.find(candidate => candidate.id === e.target.value)
          if (template) onChange(mapLayerTemplateForm(template, t))
        }}
        aria-describedby={`${id}-hint`}
        className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
      >
        <option value="" disabled>
          {t('mapLayerTemplates.choose')}
        </option>
        {groups(offered).map(templates => (
          <optgroup
            key={templates[0].id}
            label={t('mapLayerTemplates.group', {
              region: t(`mapLayerTemplates.regions.${templates[0].region}`),
              category: t(`mapLayers.categories.${templates[0].category}`),
            })}
          >
            {templates.map(({ id: templateId }) => (
              <option key={templateId} value={templateId}>
                {t(`mapLayerTemplates.names.${templateId}`)}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
      <div id={`${id}-hint`} role="status" className="text-xs text-neutral-500 dark:text-neutral-400 space-y-1">
        {chosen ? (
          <>
            <ul className="flex flex-wrap gap-x-4">
              <li>
                {t('mapLayerTemplates.license')}{' '}
                <a href={chosen.license.url} target="_blank" rel="noopener noreferrer" className={LINK_CLASS}>
                  {chosen.license.name}
                </a>
              </li>
              <li>
                <a href={chosen.source} target="_blank" rel="noopener noreferrer" className={LINK_CLASS}>
                  {t('mapLayerTemplates.source')}
                </a>
              </li>
              <li>{t('mapLayerTemplates.checked', { date: formatDateOnly(chosen.checked) })}</li>
            </ul>
            {chosen.httpsOnly && window.location.protocol !== 'https:' && (
              <p className="text-amber-700 dark:text-amber-300">{t('mapLayerTemplates.httpsOnly')}</p>
            )}
            {note && <p className="text-amber-700 dark:text-amber-300">{t(note)}</p>}
          </>
        ) : (
          <p>{t('mapLayerTemplates.hint')}</p>
        )}
      </div>
    </div>
  )
}
