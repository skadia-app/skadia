import { useTranslation } from 'react-i18next'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import {
  findMapLayerTemplate,
  MAP_LAYER_TEMPLATES,
  mapLayerTemplateForm,
  mapLayerTemplateNote,
} from '@/lib/mapLayerTemplates'
import { formatDateOnly } from '@/lib/taskLabels'

/** Region and topic of each group in the list, in the order of the catalog. */
const GROUPS = MAP_LAYER_TEMPLATES.filter(
  ({ region, topic }, i) =>
    MAP_LAYER_TEMPLATES.findIndex(other => other.region === region && other.topic === topic) === i,
)

const LINK_CLASS = 'text-accent-DEFAULT hover:underline'

interface MapTemplateFieldProps {
  id: string
  form: MapLayerForm
  onChange: (update: MapLayerForm<'raster_tiles'>) => void
}

/** Fills the form of a new layer with the settings of an official map service. */
export default function MapTemplateField({ id, form, onChange }: MapTemplateFieldProps) {
  const { t } = useTranslation()
  // Read from the form: after the address is changed it is no longer this map.
  const chosen = findMapLayerTemplate(form)
  const note = chosen && mapLayerTemplateNote(chosen, 'full')

  return (
    <div className="space-y-1">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {t('mapLayerTemplates.label')}
      </label>
      <select
        id={id}
        value={chosen?.id ?? ''}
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
        {GROUPS.map(({ region, topic }) => (
          <optgroup
            key={`${region}/${topic}`}
            label={t('mapLayerTemplates.group', {
              region: t(`mapLayerTemplates.regions.${region}`),
              topic: t(`mapLayerTemplates.topics.${topic}`),
            })}
          >
            {MAP_LAYER_TEMPLATES.filter(template => template.region === region && template.topic === topic).map(
              ({ id: templateId }) => (
                <option key={templateId} value={templateId}>
                  {t(`mapLayerTemplates.names.${templateId}`)}
                </option>
              ),
            )}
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
