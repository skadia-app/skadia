import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { fetchGear } from '@/api/gear'
import { useWorkshop, type WorkshopTarget } from '@/api/workshop'
import { CostNames } from '../costs/costNames'
import { WorkshopComparisons } from '../costs/WorkshopComparisons'
import { WorkshopCosts } from '../costs/WorkshopCosts'
import { useRecords } from '../useRecords'
import type { EquipmentDetailProps } from './types'
import { useGearDocuments } from '../../useDocuments'
import { LoadFailed } from '../readState'
import { uniqueRows } from '../rows'
import { comparisonSelection } from '../workshopLinks'

/** Postings of one piece of equipment for the selected range, and comparisons of periods and parts. */
export function EquipmentCosts({ gear, head, rows, selection, links, editors }: EquipmentDetailProps) {
  const { from, through } = selection.range
  const valid = selection.rangeValid
  const costs = useWorkshop({ view: 'costs', gear: gear.id, from, through }, valid)
  const allCosts = useWorkshop({ view: 'costs', gear: gear.id })
  const events = useRecords({ view: 'equipment', gear: gear.id, section: 'events' }, true, true)
  const documents = useGearDocuments(gear.id)
  const { data: equipment } = useQuery({ queryKey: ['gear'], queryFn: () => fetchGear(undefined) })
  const gearNames = useMemo(() => new Map(equipment?.map(item => [item.id, item.name])), [equipment])
  // Postings can name parts that are stored or mounted elsewhere today; the cost views list them as items.
  const costRows = uniqueRows(head.gear && [head.gear], rows, costs.data?.items, allCosts.data?.items)

  function selectTarget(target: WorkshopTarget) {
    if (target.kind === 'part') links.edit({ tab: 'components', component: target.id, focus: null })
  }

  return (
    <CostNames value={gearNames}>
      <div className="space-y-8">
        {costs.isError && <LoadFailed onRetry={costs.refetch} />}
        <WorkshopCosts
          costs={costs.data?.costs}
          pending={costs.isFetching && !costs.data}
          allCosts={allCosts.data?.costs}
          rows={costRows}
          zone={head.zone}
          query={{ gear: gear.id, from, through }}
          documents={documents.data}
          events={events.view?.events}
          focus={links.search.get('focus') || undefined}
          onTargetSelect={selectTarget}
          onReview={(changes, onCommitted) => editors.start(changes, () => onCommitted())}
        />
        {/* The comparison fetches its own data; the page range and address only fill in its fields. */}
        <WorkshopComparisons
          rows={costRows}
          zone={head.zone}
          query={{ ...comparisonSelection(links.search), gear: gear.id, from, through }}
          onPositionClear={() => links.edit({ position: null }, true)}
          onTargetSelect={selectTarget}
        />
      </div>
    </CostNames>
  )
}
