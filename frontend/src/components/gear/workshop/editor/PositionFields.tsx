import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { nameOf } from '../rows'
import { SelectField, useSlotTitle } from './fields'
import type { Position } from './positions'

/** A position in a list. One that is taken names the part there and cannot be chosen. */
export function PositionOption({ value, label, occupant }: { value: string; label: string; occupant?: WorkshopRow }) {
  const { t } = useTranslation()
  return (
    <option value={value} disabled={!!occupant}>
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
  value,
  onChange,
}: {
  schema: EffectiveGearSchema
  holder?: WorkshopRow
  positions: readonly Position[]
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
        <PositionOption key={slot.key} value={slot.key} label={title(slot, holder)} occupant={occupant} />
      ))}
    </SelectField>
  )
}
