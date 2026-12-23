import { ChevronRight } from 'lucide-react'
import { Link } from 'react-router-dom'
import type { WorkshopRow } from '@/api/workshop'
import { OpeningNote } from '../OpeningNote'
import {
  EquipmentCareChips,
  EquipmentNotice,
  EquipmentPicture,
  EquipmentTypeCheck,
  useEquipmentFacts,
  type EquipmentViewProps,
} from './equipment'

/** Equipment as a compact list; shows exactly the rows and order of the card layout. */
export function EquipmentList({ rows, links, renderImage, nameDetails, zone }: EquipmentViewProps) {
  return (
    <ul className="@container divide-y divide-neutral-200 rounded-xl border border-neutral-200 bg-white dark:divide-neutral-800 dark:border-neutral-800 dark:bg-neutral-950">
      {rows.map(row => (
        <EquipmentLine
          key={row.target.id}
          row={row}
          links={links}
          renderImage={renderImage}
          zone={zone}
          detail={nameDetails?.get(row.target.id)}
        />
      ))}
    </ul>
  )
}

function EquipmentLine({
  row,
  links,
  renderImage,
  detail,
  zone,
}: { row: WorkshopRow; detail?: string } & Omit<EquipmentViewProps, 'rows' | 'nameDetails'>) {
  const facts = useEquipmentFacts(row, zone)
  return (
    <li className="min-w-0 space-y-1 px-3 py-2">
      {/* Fixed columns line up the rows; narrow lists stack usage and maintenance below the name. */}
      <Link
        to={links.url(row.target.id)}
        className="group grid min-w-0 grid-cols-[2rem_minmax(0,1fr)_1rem] items-center gap-x-3 gap-y-1 rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT @xl:grid-cols-[2rem_minmax(0,1fr)_6.5rem_6rem_8.5rem_1rem]"
      >
        <EquipmentPicture row={row} Icon={facts.Icon} renderImage={renderImage} size="small" />
        <span className="min-w-0">
          <span className="block text-sm font-semibold wrap-anywhere group-hover:text-accent-DEFAULT">{row.name}</span>
          <span className="block text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">
            {[facts.type, detail, facts.lifecycle, facts.bought].filter(Boolean).join(' · ')}
          </span>
          <OpeningNote totals={row.totals} metrics={facts.metrics} zone={zone} />
        </span>
        <span className="flex flex-wrap gap-x-3 text-sm tabular-nums @max-xl:order-1 @max-xl:col-start-2 @xl:flex-col @xl:items-end">
          {facts.usage.map(value => (
            <span key={value}>{value}</span>
          ))}
        </span>
        <span className="text-sm text-neutral-600 tabular-nums @max-xl:order-2 @max-xl:col-start-2 @xl:text-end dark:text-neutral-400">
          {facts.activities}
        </span>
        <EquipmentCareChips row={row} className="@max-xl:order-3 @max-xl:col-start-2 @xl:justify-end" />
        <ChevronRight className="size-4 shrink-0 text-neutral-400 @xl:col-start-6 @xl:row-start-1" aria-hidden="true" />
      </Link>
      <div className="ps-11">
        <EquipmentTypeCheck row={row} links={links} />
        <EquipmentNotice row={row} links={links} />
      </div>
    </li>
  )
}
