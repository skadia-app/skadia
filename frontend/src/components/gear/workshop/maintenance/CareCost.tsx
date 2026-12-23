import { useGearDocuments } from '../../useDocuments'
import { ServiceCostFields, useCostInputs } from '../costs/CostAttachments'
import type { CostRow } from '../costs/types'
import type { CareCostContext } from './types'

/**
 * The cost of logged maintenance, booked against the page's equipment or the account. Removing an entry decides on
 * every booking of the account that belongs to it, wherever its part was mounted.
 */
export function CareCost({
  context,
  rows,
  gearId,
}: {
  context: CareCostContext
  rows: readonly CostRow[]
  gearId?: string
}) {
  const inputs = useCostInputs(context.action === 'delete' ? undefined : gearId)
  const documents = useGearDocuments(gearId ?? '')
  return <ServiceCostFields context={context} rows={rows} {...inputs} documents={documents.data} />
}
