import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { fieldClass, inputClass } from '../controls'
import { useGearNameDetails } from '../equipmentNames'
import { targetKey } from '../rows'
import { bikeFamilyOf, catalogSlots, excluded, slotsFor } from './catalog'
import { grid, placedTitle, SelectField, useSlotTitle } from './fields'
import type { BikeChoice } from './bikePositions'
import { BikeSide, PositionOption, PositionSelect } from './PositionFields'
import { suggestedSlot } from './placement'
import { withOccupants, type OccupantOf, type Position } from './positions'

/** Chooses equipment or an assembly and the position there. */
export function Destination({
  schema,
  parents,
  selected,
  selectedLabel,
  currentSlot,
  bike,
  onBikePosition,
  positions,
  occupantOf,
  slotKey,
  errors = 'parent slot occupied excluded',
  onParent,
  onSlot,
  onPlace,
  stock,
  rows = parents,
  typeKey,
}: {
  schema: EffectiveGearSchema
  parents: WorkshopRow[]
  /** Equipment and parts that name where an assembly is. */
  rows?: readonly WorkshopRow[]
  /** The type of the part placed, for the positions the catalog suggests. */
  typeKey?: string
  selected: string
  /** Names the chosen holder where the part does not fit it, e.g. a recorded one. */
  selectedLabel?: string
  /** The position the part has so far, kept on another holder if it is free there. */
  currentSlot?: string
  bike?: BikeChoice
  onBikePosition?: (position: string) => void
  positions: readonly Position[]
  occupantOf: OccupantOf
  slotKey?: string
  /** The problems these fields answer. */
  errors?: string
  /** Comes with the position to start with there. */
  onParent: (key: string, slot: string) => void
  onSlot: (slot: string) => void
  /** Chooses an assembly on the equipment together with the position on it. */
  onPlace?: (key: string, slot: string) => void
  stock?: boolean
}) {
  const { t } = useTranslation()
  const parent = parents.find(p => targetKey(p.target) === selected)
  const inStock = stock && !selected
  const nameDetails = useGearNameDetails(parents)
  const optionTitle = (p: WorkshopRow) => {
    const detail = p.target.kind === 'gear' ? nameDetails.get(p.target.id) : undefined
    const title = placedTitle(p, rows, t('workshop.editor.stock'))
    return detail ? `${title} · ${detail}` : title
  }
  const title = useSlotTitle(schema)
  // A part that belongs on an assembly of the chosen equipment, e.g. a brake rotor on its wheels.
  const places =
    onPlace && typeKey && !positions.length && parent?.target.kind === 'gear'
      ? parents
          .filter(p => p.target.kind === 'part' && p.at.gearId === parent.target.id)
          .flatMap(p =>
            withOccupants(
              p,
              slotsFor(schema, p, { typeKey }).filter(slot => !excluded(p, slot)),
              occupantOf,
            ).map(({ slot, occupant }) => ({
              parent: targetKey(p.target),
              slot: slot.key,
              label: title(slot, p),
              holder: optionTitle(p),
              occupant,
            })),
          )
      : []
  return (
    <div className={grid} data-error={errors}>
      <SelectField
        label={t('workshop.editor.destination')}
        value={selected}
        onChange={key => {
          const holder = parents.find(p => targetKey(p.target) === key)
          onParent(key, typeKey ? suggestedSlot(schema, holder, { typeKey }, occupantOf, currentSlot) : '')
        }}
      >
        {selected && !parent && (
          <option value={selected} disabled>
            {selectedLabel ?? t('workshop.editor.choose')}
          </option>
        )}
        <option value="" disabled={!stock}>
          {t(stock ? 'workshop.editor.stock' : 'workshop.editor.choose')}
        </option>
        {(['gear', 'part'] as const).map(kind => {
          const list = parents.filter(p => p.target.kind === kind)
          return list.length ? (
            <optgroup key={kind} label={t(kind === 'gear' ? 'gearPages.detail.allGear' : 'workshop.editor.assemblies')}>
              {list.map(p => (
                <option key={targetKey(p.target)} value={targetKey(p.target)}>
                  {optionTitle(p)}
                </option>
              ))}
            </optgroup>
          ) : null
        })}
      </SelectField>
      {!parents.length && typeKey && bikeFamilyOf(schema, { typeKey }) === 'crank_arm' && (
        <p className="self-end text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.bike.needsCrankset')}</p>
      )}
      {/* The positions follow the type of the part, so there are none to choose before it. */}
      {!inStock &&
        parent &&
        typeKey &&
        (positions.length > 0 ? (
          <PositionSelect
            schema={schema}
            holder={parent}
            positions={positions}
            allowOccupied={!!bike}
            value={slotKey ?? ''}
            onChange={onSlot}
          />
        ) : (
          !bike &&
          (places.length > 0 || !parent.identity?.definition.template) && (
            <FreeSlot
              key={targetKey(parent.target)}
              places={places}
              onPlace={onPlace}
              named={!parent.identity?.definition.template}
              suggestions={withOccupants(
                parent,
                catalogSlots(schema, parent, { typeKey }).filter(
                  slot => !places.some(place => place.label === title(slot, parent)),
                ),
                occupantOf,
              )}
              value={slotKey ?? ''}
              title={slot => title(slot, parent)}
              onChange={onSlot}
            />
          )
        ))}
      {parent && bike?.sides && onBikePosition && (
        <BikeSide sides={bike.sides} value={bike.bikePosition} onChange={onBikePosition} />
      )}
    </div>
  )
}

const otherSlot = '\u0000other'

/** An optional free position: the catalog's positions for the part when known, or any name. */
function FreeSlot({
  places,
  onPlace,
  named,
  suggestions,
  value,
  title,
  onChange,
}: {
  /** Positions on assemblies of the equipment; choosing one mounts the part there. */
  places: readonly { parent: string; slot: string; label: string; holder: string; occupant?: WorkshopRow }[]
  onPlace?: (key: string, slot: string) => void
  /** Whether the equipment takes any name for a position. */
  named: boolean
  suggestions: readonly Position[]
  value: string
  title: (slot: WorkshopSlot) => string
  onChange: (value: string) => void
}) {
  const { t } = useTranslation()
  const known = suggestions.some(({ slot }) => slot.key === value)
  const [other, setOther] = useState(!!value && !known)
  const text = (
    <label className={fieldClass}>
      <span>{t(suggestions.length ? 'workshop.editor.otherSlotName' : 'workshop.editor.freeSlot')}</span>
      <input className={inputClass} value={value} onChange={e => onChange(e.target.value)} />
    </label>
  )
  if (!suggestions.length && !places.length) return text
  return (
    <>
      <SelectField
        label={t('workshop.editor.freeSlot')}
        value={other ? otherSlot : value}
        onChange={next => {
          const place = places.find(item => `${item.parent}/${item.slot}` === next)
          if (place) return onPlace?.(place.parent, place.slot)
          setOther(next === otherSlot)
          onChange(next === otherSlot ? '' : next)
        }}
      >
        <option value="">{t('workshop.editor.noSlot')}</option>
        {places.map(place => (
          <PositionOption
            key={`${place.parent}/${place.slot}`}
            value={`${place.parent}/${place.slot}`}
            label={`${place.label} · ${place.holder}`}
            occupant={place.occupant}
          />
        ))}
        {suggestions.map(({ slot, occupant }) => (
          <PositionOption key={slot.key} value={slot.key} label={title(slot)} occupant={occupant} />
        ))}
        {named && <option value={otherSlot}>{t('workshop.editor.otherSlot')}</option>}
      </SelectField>
      {other && text}
    </>
  )
}
