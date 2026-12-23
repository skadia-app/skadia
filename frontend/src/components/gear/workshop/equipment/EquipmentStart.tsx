import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { isWholeMetric, metricInput } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { title } from '../catalog/model'
import { OpeningField, UnitField, type OpeningDraft } from './EquipmentOpeningFields'
import { fieldClass, inputClass } from '../controls'
import type { equipmentStart } from './typeStart'

/** How the parts of new equipment get there: a template's key after the prefix, or one of the fixed ways. */
export type Assembly = '' | 'parts' | 'capture' | `template:${string}`

/** The fields that fit the chosen type: usage with a goal or inspections, and how its parts are set up. */
export function EquipmentStart({
  start: { bike, focus, templates, partsList },
  canCapture,
  openings,
  onOpenings,
  limit,
  onLimit,
  assembly,
  onAssembly,
}: {
  start: ReturnType<typeof equipmentStart>
  /** Other equipment exists that a template can be created from. */
  canCapture: boolean
  openings: OpeningDraft
  onOpenings: (draft: OpeningDraft) => void
  limit: string
  onLimit: (value: string) => void
  assembly: Assembly
  onAssembly: (value: Assembly) => void
}) {
  const { t, i18n } = useTranslation()
  const { units } = useUnitFormatters().options
  const language = supportedLanguageFrom(i18n.language)
  const mounting = templates.length > 0 || partsList
  if (!focus && !mounting) return null
  return (
    <div className="space-y-4">
      {focus && (
        <div className="grid gap-x-6 gap-y-3 sm:grid-cols-2">
          <OpeningField
            metric={focus.usage}
            label={t(`workshop.equipment.start.${focus.key}.usage`)}
            draft={openings}
            onChange={onOpenings}
          />
          <div className="space-y-1">
            <UnitField
              label={t(`workshop.equipment.start.${focus.key}.limit`)}
              unit={
                focus.task.metric === 'elapsed_days'
                  ? t('gearPages.service.units.days')
                  : metricInput(focus.task.metric, units).unit
              }
              whole={isWholeMetric(focus.task.metric)}
              min={isWholeMetric(focus.task.metric) ? 1 : 0}
              value={limit}
              onChange={onLimit}
            />
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t(`workshop.equipment.start.${focus.key}.help`)}
            </p>
          </div>
        </div>
      )}
      {mounting && (
        <div className="space-y-1">
          <label className={fieldClass}>
            {t('workshop.equipment.start.assembly')}
            <select
              className={inputClass}
              value={assembly}
              onChange={event => onAssembly(event.target.value as Assembly)}
            >
              <option value="">{t('workshop.equipment.start.later')}</option>
              {templates.map(template => (
                <option key={template.key} value={`template:${template.key}`}>
                  {t('workshop.equipment.start.template', { name: title(template, language) })}
                </option>
              ))}
              {canCapture && (
                <option value="capture">
                  {t(bike ? 'workshop.equipment.start.capture' : 'workshop.catalog.fromInventory')}
                </option>
              )}
              {partsList && <option value="parts">{t('workshop.equipment.start.parts')}</option>}
            </select>
          </label>
          {assembly && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t(
                assembly === 'parts'
                  ? 'workshop.equipment.componentsHelp'
                  : assembly === 'capture'
                    ? 'workshop.equipment.start.captureHelp'
                    : 'workshop.equipment.start.templateHelp',
              )}
            </p>
          )}
        </div>
      )}
    </div>
  )
}
