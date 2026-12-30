import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useGearSchema } from '@/lib/gearSchema'
import { excluded, freeCrankMeter, partHolders, slotsFor } from './catalog'
import type { WorkshopRow } from '@/api/workshop'
import { usable } from '../rows'
import { placedTitle, SelectField } from './fields'
import { FormActions, mutedClass } from '../controls'

/** Stored parts that may be mounted in the assembly, in one of its positions when it has a template. */
export function attachable(
  schema: ReturnType<typeof useGearSchema>,
  assembly: WorkshopRow,
  equipment: readonly WorkshopRow[],
  inventory: readonly WorkshopRow[],
) {
  const accepts = partHolders(schema, equipment, inventory)
  const template = !!assembly.identity?.definition.template
  return inventory.filter(
    part =>
      part.at.free &&
      part.target.id !== assembly.target.id &&
      usable(part) &&
      (!template ||
        freeCrankMeter(schema, assembly, part) ||
        slotsFor(schema, assembly, part).some(slot => !excluded(assembly, slot))) &&
      accepts(assembly, part, part),
  )
}

/** First step of mounting a stored part in an assembly: choose the part. */
export function AttachPart({
  assembly,
  equipment,
  inventory,
  onChoose,
  onCancel,
}: {
  assembly: WorkshopRow
  equipment: readonly WorkshopRow[]
  inventory: readonly WorkshopRow[]
  onChoose: (part: WorkshopRow) => void
  onCancel: () => void
}) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const candidates = attachable(schema, assembly, equipment, inventory)
  const [selected, setSelected] = useState('')
  const part = candidates.find(item => item.target.id === selected)
  return (
    <form
      className="space-y-4 text-sm"
      onSubmit={event => {
        event.preventDefault()
        if (part) onChoose(part)
      }}
    >
      <p className={mutedClass}>{t('workshop.parts.attach.help', { name: assembly.name })}</p>
      {candidates.length > 0 && (
        <SelectField label={t('workshop.parts.attach.part')} value={selected} onChange={setSelected}>
          <option value="" disabled>
            {t('workshop.editor.choose')}
          </option>
          {candidates.map(item => (
            <option key={item.target.id} value={item.target.id}>
              {placedTitle(item, [...equipment, ...inventory], t('workshop.editor.stock'))}
            </option>
          ))}
        </SelectField>
      )}
      <FormActions
        problem={part ? undefined : t(`workshop.parts.attach.${candidates.length ? 'choose' : 'none'}`)}
        label={t('workshop.parts.attach.next')}
        onClose={onCancel}
      />
    </form>
  )
}
