import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { secondaryClass } from '../controls'
import { nameOf } from '../rows'
import { SelectField, useSlotTitle } from './fields'
import type { BikeSides } from './bikePositions'
import { canReplace } from './placement'
import { allowsIntent } from './plan'
import type { Position } from './positions'

/** A personal position retains its local name. Its mounting side is a separate choice. */
export function BikeSide({
  sides,
  value,
  onChange,
}: {
  sides: BikeSides
  value?: string
  onChange: (side: string) => void
}) {
  const { t } = useTranslation()
  return (
    <SelectField
      label={t('workshop.bike.mountSide', { defaultValue: 'Mounting side' })}
      value={value ?? ''}
      onChange={onChange}
    >
      <option disabled value="">
        {t('workshop.editor.choose')}
      </option>
      <option value={sides.left}>{t('workshop.bike.mountLeft', { defaultValue: 'Left' })}</option>
      <option value={sides.right}>{t('workshop.bike.mountRight', { defaultValue: 'Right' })}</option>
    </SelectField>
  )
}

/** A taken position names the part there. Bike conflicts are resolved during review. */
export function PositionOption({
  value,
  label,
  occupant,
  allowOccupied,
}: {
  value: string
  label: string
  occupant?: WorkshopRow
  allowOccupied?: boolean
}) {
  const { t } = useTranslation()
  return (
    <option value={value} disabled={!!occupant && !allowOccupied}>
      {occupant
        ? t('workshop.editor.occupiedBy', {
            position: label,
            // A new part that takes the position may still be without a name.
            name: nameOf(occupant) || t('workshop.editor.replacement'),
          })
        : label}
    </option>
  )
}

/** Chooses one of the positions a part fits on its holder. */
export function PositionSelect({
  schema,
  holder,
  positions,
  allowOccupied,
  value,
  onChange,
}: {
  schema: EffectiveGearSchema
  holder?: WorkshopRow
  positions: readonly Position[]
  allowOccupied?: boolean
  value: string
  onChange: (slot: string) => void
}) {
  const { t } = useTranslation()
  const title = useSlotTitle(schema)
  return (
    <SelectField label={t('workshop.editor.slot')} value={value} onChange={onChange}>
      <option disabled value="">
        {t('workshop.editor.choose')}
      </option>
      {positions.map(({ slot, occupant }) => (
        <PositionOption
          key={slot.key}
          value={slot.key}
          label={title(slot, holder)}
          occupant={occupant}
          allowOccupied={allowOccupied}
        />
      ))}
    </SelectField>
  )
}

/** Opens the swap of another part, with the part that takes its place if there is one. */
export type SwapOther = (occupant: WorkshopRow, replacement?: WorkshopRow) => void

/**
 * Names the parts that hold every position in question, and the ways on: put this part in the place of one of them, or
 * replace that one instead.
 */
export function OccupiedPositions({
  schema,
  holder,
  positions,
  part,
  rows,
  onSwap,
}: {
  schema: EffectiveGearSchema
  holder?: WorkshopRow
  positions: readonly Position[]
  /** The recorded part that is without a place. */
  part?: WorkshopRow
  rows: readonly WorkshopRow[]
  onSwap?: SwapOther
}) {
  const { t } = useTranslation()
  const title = useSlotTitle(schema)
  const label = (slot: WorkshopSlot) => (slot.componentType ? title(slot, holder) : slot.key)
  return (
    <div role="alert" tabIndex={-1} data-error="occupied" className="space-y-2 text-sm">
      <p className="text-rose-700 dark:text-rose-300">{t('workshop.editor.errors.occupied')}</p>
      <ul className="space-y-2">
        {positions.map(({ slot, occupant }) =>
          occupant ? (
            <li key={slot.key} className="space-y-1">
              <p>{t('workshop.editor.occupiedBy', { position: label(slot), name: nameOf(occupant) })}</p>
              {onSwap && allowsIntent(schema, occupant, 'swap') && (
                <div className="flex flex-wrap gap-2">
                  {part && canReplace(schema, rows, occupant, part) && (
                    <button type="button" className={secondaryClass} onClick={() => onSwap(occupant, part)}>
                      {t('workshop.editor.replaceBy', { old: nameOf(occupant), name: nameOf(part) })}
                    </button>
                  )}
                  <button type="button" className={secondaryClass} onClick={() => onSwap(occupant)}>
                    {t('workshop.editor.replaceOther', { name: nameOf(occupant) })}
                  </button>
                </div>
              )}
            </li>
          ) : null,
        )}
      </ul>
    </div>
  )
}
