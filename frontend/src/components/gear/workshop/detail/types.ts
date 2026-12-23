import type { Gear } from '@/api/types'
import type { WorkshopRow, WorkshopView } from '@/api/workshop'
import type { useWorkshopSelection } from '../selection'
import type { useWorkshopEditors } from '../WorkshopEditors'
import type { useWorkshopLinks } from '../workshopLinks'

/** What every tab of an equipment detail page in the workshop receives from the page. */
export interface EquipmentDetailProps {
  gear: Gear
  /** The equipment view of the page for the selected range, without part rows. */
  head: WorkshopView
  /** The parts that belong to the equipment in the selected range. */
  rows: readonly WorkshopRow[]
  selection: ReturnType<typeof useWorkshopSelection>
  links: ReturnType<typeof useWorkshopLinks>
  editors: ReturnType<typeof useWorkshopEditors>
}
