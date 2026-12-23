import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { careActions } from '../careActions'
import { useCareSummary } from '../careSummary'
import { formatWorkshopTotal } from '../format'
import { secondaryClass } from '../controls'
import { PartMaintenance } from '../PartMaintenance'
import { equipmentMetrics } from '../partPresentation'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import type { EquipmentDetailProps } from './types'

/** Usage with goals and inspections of equipment that is used as a whole, e.g. shoes or a rope. */
export function EquipmentUse({
  row,
  zone,
  readOnly,
  links,
  editors,
  onParts,
}: Pick<EquipmentDetailProps, 'links' | 'editors'> & {
  row: WorkshopRow
  zone: string
  readOnly: boolean
  /** Shows the parts list all the same. */
  onParts: () => void
}) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const units = useUnitFormatters()
  const care = useCareSummary(zone).maintenanceOf(row, undefined, notice =>
    links.openNotice({ ...notice, gearId: row.target.id }),
  )
  const { record, edit } = careActions(row, editors.open, editors.openCare)
  return (
    <div className="max-w-2xl space-y-4">
      <section aria-labelledby="equipment-use" className="space-y-2">
        <h3 id="equipment-use" className="text-sm font-semibold">
          {t('workshop.equipment.use.title')}
        </h3>
        <dl className="grid grid-cols-2 gap-x-6 gap-y-1 text-sm sm:grid-cols-3">
          {equipmentMetrics(schema, row.typeKey, row.scope).map(metric => (
            <div key={metric}>
              <dt className="text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
              <dd className="text-lg font-semibold tabular-nums">{formatWorkshopTotal(metric, row.lifetime, units)}</dd>
            </div>
          ))}
        </dl>
      </section>
      <PartMaintenance
        heading
        // A goal is a plan too, even if nothing recurs.
        value={{ ...care, hasRecurring: care.hasRecurring || care.tasks.length > 0 }}
        onCreate={readOnly ? undefined : () => editors.open('interval', row)}
        onRecord={readOnly ? undefined : record}
        onEdit={readOnly ? undefined : edit}
      />
      <button type="button" className={secondaryClass} onClick={onParts}>
        {t('workshop.equipment.use.showParts')}
      </button>
    </div>
  )
}
