import { ArrowLeftRight, Droplet, RefreshCw, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { ComponentType } from '@/lib/generatedGearSchema'
import type { WorkshopRow } from '@/api/workshop'
import { secondaryClass, primaryClass } from './controls'
import { usePartActionLabel } from './usePartActionLabel'

/** Part types that can replace this part in its position, e.g. a tube for sealant. */
export function alternativeTypes(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  parent: WorkshopRow | undefined,
  slotKey: string | undefined,
): ComponentType[] {
  const slots = parent?.identity?.definition.template?.slots ?? []
  const slot = slots.find(item => item.key === slotKey)
  if (!slot?.alternative) return []
  return slots.flatMap(item => {
    if (item.alternative !== slot.alternative || item.componentType === row.typeKey) return []
    const type = schema.componentTypes?.find(entry => entry.key === item.componentType)
    return type ? [type] : []
  })
}

export interface PartWorkProps {
  row: WorkshopRow
  behavior?: string
  /** Where the part sits, e.g. "Front wheel · Front". */
  place?: string
  /** Summary of the latest work, e.g. the last refill. */
  summary?: string
  alternatives: readonly ComponentType[]
  /** Refill a fill or replace single pieces of a set. */
  onWork: () => void
  /** Replace a fill with a new one: the old fill counts as used up, its history stays. */
  onRenew?: () => void
  /** Swap the part for one of another type in the same position. */
  onSwitch: (typeKey: string) => void
}

/** Direct work on a fill or set inside an assembly, without going through a swap first. */
export function PartWork({ row, behavior, place, summary, alternatives, onWork, onRenew, onSwitch }: PartWorkProps) {
  const { t } = useTranslation()
  const label = usePartActionLabel()
  const fill = behavior === 'fill'
  if (!fill && behavior !== 'set' && !alternatives.length) return null
  return (
    <section
      className="space-y-2 rounded-lg bg-neutral-50 p-3 text-sm dark:bg-neutral-800/50"
      aria-label={t('workshop.parts.work.title')}
    >
      {place && <p className="text-xs text-neutral-600 dark:text-neutral-400">{place}</p>}
      {summary && <p className="font-medium">{summary}</p>}
      {(fill || behavior === 'set') && (
        <button
          type="button"
          className={`${fill ? primaryClass : `${secondaryClass} bg-white dark:bg-neutral-900`} w-full`}
          onClick={onWork}
        >
          {fill ? <Droplet className="size-4" aria-hidden="true" /> : <Wrench className="size-4" aria-hidden="true" />}
          {label('work', row)}
        </button>
      )}
      {fill && onRenew && (
        <button type="button" className={`${secondaryClass} w-full bg-white dark:bg-neutral-900`} onClick={onRenew}>
          <RefreshCw className="size-4" aria-hidden="true" />
          {label('swap', row)}
        </button>
      )}
      {alternatives.map(type => (
        <button
          type="button"
          key={type.key}
          className={`${secondaryClass} w-full bg-white dark:bg-neutral-900`}
          onClick={() => onSwitch(type.key)}
        >
          <ArrowLeftRight className="size-4" aria-hidden="true" />
          {label('swap', row, type.key)}
        </button>
      ))}
    </section>
  )
}
