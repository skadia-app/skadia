import { useTranslation } from 'react-i18next'
import type { WorkshopTarget } from '@/api/workshop'
import { OperationCorrection } from '../history/OperationCorrection'
import { CareCost } from '../maintenance/CareCost'
import { WorkshopMaintenance } from '../maintenance/Maintenance'
import type { CareView } from '../maintenance/types'
import { Rotation } from '../rotation/Rotation'
import { useCareRecords } from '../useCareRecords'
import type { EquipmentDetailProps } from './types'

const careViews: readonly CareView[] = ['tasks', 'measurements', 'log', 'rotation']

/** Maintenance, measurements, work log and chain rotation of one piece of equipment. */
export function EquipmentCare({ gear, head, rows, selection, links, editors }: EquipmentDetailProps) {
  const { t } = useTranslation()
  const care = useCareRecords({ view: 'equipment', gear: gear.id }, careViews, selection, links)
  const careRows = head.gear ? [head.gear, ...rows] : rows

  function selectTarget(target: WorkshopTarget) {
    if (target.kind === 'part') links.edit({ tab: 'components', component: target.id, care: null, focus: null })
  }

  return (
    <WorkshopMaintenance
      key={gear.id}
      rows={careRows}
      zone={head.zone}
      now={head.now}
      {...care}
      onTargetSelect={selectTarget}
      onReview={(changes, onCommitted) => editors.start(changes, () => onCommitted())}
      renderCostFields={context => <CareCost context={context} rows={careRows} gearId={gear.id} />}
      renderWorkCorrection={context => (
        <OperationCorrection {...context} rows={careRows} zone={head.zone} links={links} start={editors.start} />
      )}
      rotation={
        head.gear
          ? context => (
              <Rotation
                gear={head.gear!}
                inventory={editors.inventory}
                loading={editors.inventoryPending}
                rotations={head.rotations ?? []}
                zone={head.zone}
                focusId={context.focusId}
                showTitle={false}
                readOnly={selection.historical}
                onReview={(changes, onCommitted) => editors.start(changes, onCommitted && (() => onCommitted()))}
                onPart={id => links.edit({ tab: 'components', component: id, care: null, focus: null })}
                onNewPart={(typeKey, position) => editors.openNewPart(typeKey, position.position)}
                onMeasure={(target, options) =>
                  context.edit({
                    kind: 'point',
                    target,
                    seriesId: options.seriesId,
                    preset: {
                      name: t('workshop.rotation.elongation'),
                      key: options.key,
                      unit: options.unit,
                      direction: options.direction,
                      limit: options.limit,
                    },
                  })
                }
              />
            )
          : undefined
      }
    />
  )
}
