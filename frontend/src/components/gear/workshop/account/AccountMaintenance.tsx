import type { WorkshopRow, WorkshopTarget, WorkshopView } from '@/api/workshop'
import { OperationCorrection } from '../history/OperationCorrection'
import { CareCost } from '../maintenance/CareCost'
import { WorkshopMaintenance } from '../maintenance/Maintenance'
import type { CareView } from '../maintenance/types'
import type { useWorkshopSelection } from '../selection'
import { useCareRecords } from '../useCareRecords'
import type { useWorkshopEditors } from '../WorkshopEditors'
import type { useWorkshopLinks } from '../workshopLinks'

const careViews: readonly CareView[] = ['tasks', 'measurements', 'log']

export interface AccountMaintenanceProps {
  head: WorkshopView
  /** Equipment and parts of the account, with their care data. */
  rows: readonly WorkshopRow[]
  selection: ReturnType<typeof useWorkshopSelection>
  links: ReturnType<typeof useWorkshopLinks>
  editors: Pick<ReturnType<typeof useWorkshopEditors>, 'start'>
}

/** The maintenance plan across all equipment and stock of the account. */
export function AccountMaintenance({ head, rows, selection, links, editors }: AccountMaintenanceProps) {
  const care = useCareRecords({ view: 'inventory' }, careViews, selection, links)

  function selectTarget(target: WorkshopTarget) {
    if (target.kind === 'part')
      links.edit({ tab: 'inventory', component: target.id, care: null, focus: null, careFilter: null })
    else if (target.kind === 'gear') links.navigate(links.url(target.id))
  }

  return (
    <WorkshopMaintenance
      rows={rows}
      zone={head.zone}
      now={head.now}
      {...care}
      onTargetSelect={selectTarget}
      onRotationNotice={notice => links.openNotice(notice)}
      onReview={(changes, onCommitted) => editors.start(changes, () => onCommitted())}
      renderCostFields={context => <CareCost context={context} rows={rows} />}
      renderWorkCorrection={context => (
        <OperationCorrection {...context} rows={rows} zone={head.zone} links={links} start={editors.start} />
      )}
    />
  )
}
