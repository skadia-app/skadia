import { Link } from 'react-router-dom'
import type { WorkshopRow } from '@/api/workshop'
import { OpeningNote } from '../OpeningNote'
import {
  EquipmentCareChips,
  EquipmentPicture,
  EquipmentTypeCheck,
  useEquipmentFacts,
  type EquipmentViewProps,
} from './equipment'

/** Equipment as cards; shows exactly the rows and order of the list layout. */
export function EquipmentCards({ rows, links, renderImage, nameDetails, zone }: EquipmentViewProps) {
  return (
    <ul className="grid gap-3 sm:grid-cols-2">
      {rows.map(row => (
        <EquipmentCard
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

function EquipmentCard({
  row,
  links,
  renderImage,
  detail,
  zone,
}: { row: WorkshopRow; detail?: string } & Omit<EquipmentViewProps, 'rows' | 'nameDetails'>) {
  const facts = useEquipmentFacts(row, zone)
  return (
    <li className="flex min-w-0 flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950">
      {/* The chips sum up the maintenance; the notices themselves are listed once, beside the cards. */}
      <Link
        to={links.url(row.target.id)}
        className="group flex min-w-0 grow gap-3 rounded-xl p-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
      >
        <EquipmentPicture row={row} Icon={facts.Icon} renderImage={renderImage} size="large" />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <h3 className="text-base font-semibold wrap-anywhere group-hover:text-accent-DEFAULT">{row.name}</h3>
          <p className="text-xs text-neutral-600 wrap-anywhere dark:text-neutral-400">
            {[facts.type, detail, facts.lifecycle, facts.bought].filter(Boolean).join(' · ')}
          </p>
          <p className="text-sm text-neutral-700 tabular-nums dark:text-neutral-300">
            {/* A line breaks between the values, never inside one. */}
            {[...facts.usage, facts.activities]
              .filter(value => value !== undefined)
              .map(value => value.replaceAll(' ', '\u00a0'))
              .join(' · ')}
          </p>
          <OpeningNote totals={row.totals} metrics={facts.metrics} zone={zone} />
          <EquipmentCareChips row={row} className="pt-1.5" />
        </div>
      </Link>
      {/* Lines up with the texts beside the picture. */}
      <EquipmentTypeCheck row={row} links={links} className="mb-3 ml-20 self-start" />
    </li>
  )
}
