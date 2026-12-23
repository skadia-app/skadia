import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { type EffectiveGearSchema, useGearSchema } from '@/lib/gearSchema'
import { isPastInstant, resolveLocalInstant, withSeconds } from '../changeTimeValue'
import { formatChangeInstant, atLocalMidnight, changeLocalFields } from '../dates'
import { openSlots, type TypedPart } from '../editor/catalog'
import { positionLabels } from '../positionLabels'
import { slotLabel } from '../partPresentation'
import { confirmed, nameOf, holderOf, targetKey } from '../rows'
import type { ReviewMount } from './reviewTypes'
import type { WorkshopRow } from '@/api/workshop'
import { inputClass } from '../controls'

/**
 * A past instant in the workshop zone. The clock reading is optional: a plain date means the start of that local day.
 * An untouched initial instant is kept as it is, including fractions the fields do not show.
 */
export function ReviewTimeInput({
  label,
  zone,
  initial,
  value,
  onChange,
}: {
  label: string
  zone: string
  initial?: string
  value: string
  onChange: (value: string) => void
}) {
  const { t, i18n } = useTranslation()
  const [local, setLocal] = useState(() => {
    if (!initial) return { date: '', time: '' }
    const fields = changeLocalFields(zone, new Date(initial))
    if (atLocalMidnight(initial, zone)) return { date: fields.date, time: '' }
    return { date: fields.date, time: withSeconds(fields.time) ? fields.time : fields.time.slice(0, 5) }
  })
  const description = useId()
  const resolved = resolveLocalInstant(local.date, local.time, zone)
  const candidates = resolved.ok ? undefined : resolved.candidates
  const problem = !local.date
    ? undefined
    : value && !isPastInstant(value)
      ? 'future'
      : resolved.ok || candidates
        ? undefined
        : resolved.error

  function change(next: { date: string; time: string }) {
    setLocal(next)
    const result = resolveLocalInstant(next.date, next.time, zone)
    onChange(result.ok ? result.at : '')
  }

  return (
    <div className="space-y-1">
      <div className="grid gap-x-3 gap-y-2 sm:grid-cols-2">
        <label className="grid gap-1 text-sm font-medium">
          {label}
          <input
            type="date"
            className={inputClass}
            value={local.date}
            aria-invalid={!!problem}
            aria-describedby={description}
            onChange={event => change({ ...local, date: event.target.value })}
          />
        </label>
        <label className="grid gap-1 text-sm font-medium">
          <span>
            <span className="sr-only">{label}: </span>
            {t('workshop.review.time.clock')}
          </span>
          <input
            type="time"
            step={withSeconds(local.time) ? 1 : 60}
            className={inputClass}
            value={local.time}
            aria-invalid={!!problem}
            aria-describedby={description}
            onChange={event => change({ ...local, time: event.target.value })}
          />
        </label>
      </div>
      <div id={description} className="text-xs text-neutral-600 dark:text-neutral-400">
        {problem ? (
          <p className="text-rose-700 dark:text-rose-300">{t(`workshop.changes.time.errors.${problem}`)}</p>
        ) : (
          local.date && !local.time && <p>{t('workshop.review.time.dayStart')}</p>
        )}
      </div>
      {candidates && (
        <label className="grid gap-1 text-sm font-medium">
          {t('workshop.changes.time.errors.fold')}
          <select className={inputClass} value={value} onChange={event => onChange(event.target.value)}>
            <option value="">{t('workshop.changes.time.chooseOffset')}</option>
            {candidates.map(candidate => (
              <option value={candidate.at} key={candidate.at}>
                {formatChangeInstant(candidate.at, i18n.language, zone, { zoneName: true })}
              </option>
            ))}
          </select>
        </label>
      )}
    </div>
  )
}

/** Positions a part of this type can take in the chosen equipment or assembly; none are known without a choice. */
export function placeSlots(
  schema: EffectiveGearSchema,
  inventory: readonly WorkshopRow[],
  place: Pick<ReviewMount, 'gearId' | 'parentId'>,
  part: TypedPart,
) {
  const holder = inventory.find(row =>
    place.parentId
      ? row.target.kind === 'part' && row.target.id === place.parentId
      : row.target.kind === 'gear' && row.target.id === place.gearId,
  )
  return holder && openSlots(schema, holder, part)
}

/** The position kept or, where the holder offers a single one, chosen by itself. */
export function fittingSlot(slots: readonly { key: string }[] | undefined, slot: string) {
  if (slots?.some(item => item.key === slot)) return slot
  return slots?.length === 1 ? slots[0].key : ''
}

/** Whether equipment or a part is confirmed as what it is, so that parts can be recorded on it. */
function usable(row: WorkshopRow) {
  return confirmed(row) && !row.classification
}

/** Where a part was: the equipment, or with `assemblies` also an assembly with a position for it, and the position. */
export function ReviewPlaceFields<P extends Pick<ReviewMount, 'gearId' | 'parentId' | 'slot'>>({
  place,
  inventory,
  part,
  sourceId,
  assemblies = false,
  onChange,
}: {
  place: P
  inventory: readonly WorkshopRow[]
  part: TypedPart
  /** The record the place is entered for; it cannot hold itself. */
  sourceId?: string
  assemblies?: boolean
  onChange: (value: P) => void
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const equipment = inventory.filter(row => row.target.kind === 'gear' && row.target.id !== sourceId && usable(row))
  const holders = assemblies
    ? inventory.filter(
        row =>
          row.target.kind === 'part' &&
          row.target.id !== sourceId &&
          usable(row) &&
          (row.target.id === place.parentId || openSlots(schema, row, part).length > 0),
      )
    : []
  const slots = placeSlots(schema, inventory, place, part)
  // A recorded position the layout does not list stays selectable.
  const positions = [
    ...(slots ?? []).map(slot => ({ key: slot.key, label: slotLabel(schema, slot, language) })),
    ...(place.slot && !slots?.some(slot => slot.key === place.slot)
      ? [{ key: place.slot, label: positionLabels(inventory, schema, language)(place.slot) }]
      : []),
  ]
  const carrier = (row: WorkshopRow) => equipment.find(item => item.target.id === row.today.gearId)?.name
  const gearOptions = equipment.map(row => (
    <option value={targetKey(row.target)} key={row.target.id}>
      {row.name}
    </option>
  ))

  const holder = holderOf(place)
  function choose(value: string) {
    const [kind, id = ''] = value.split(':')
    const next = kind === 'part' ? { gearId: '', parentId: id } : { gearId: id, parentId: undefined }
    onChange({ ...place, ...next, slot: fittingSlot(placeSlots(schema, inventory, next, part), '') })
  }

  return (
    <div className="grid gap-x-3 gap-y-2 sm:grid-cols-2">
      <label className="grid content-start gap-1 text-sm font-medium">
        {t(holders.length ? 'workshop.review.holder' : 'workshop.review.gear')}
        <select
          className={inputClass}
          value={holder ? targetKey(holder) : ''}
          onChange={event => choose(event.target.value)}
        >
          <option value="">{t('workshop.review.select')}</option>
          {holders.length ? (
            <>
              <optgroup label={t('workshop.review.gear')}>{gearOptions}</optgroup>
              <optgroup label={t('workshop.review.assemblies')}>
                {holders.map(row => (
                  <option value={targetKey(row.target)} key={row.target.id}>
                    {[nameOf(row), carrier(row)].filter(Boolean).join(' · ')}
                  </option>
                ))}
              </optgroup>
            </>
          ) : (
            gearOptions
          )}
        </select>
      </label>
      <label className="grid content-start gap-1 text-sm font-medium">
        {t('workshop.review.position')}
        <select
          className={inputClass}
          value={place.slot}
          onChange={event => onChange({ ...place, slot: event.target.value })}
        >
          <option value="">{t('workshop.review.select')}</option>
          {positions.map(slot => (
            <option value={slot.key} key={slot.key}>
              {slot.label}
            </option>
          ))}
        </select>
        {part.typeKey && slots && positions.length === 0 && (
          <span className="text-xs font-normal text-neutral-600 dark:text-neutral-400">
            {t('workshop.review.noSlots')}
          </span>
        )}
      </label>
    </div>
  )
}

/** The start and, where it is over, the end of a mounting. */
export function ReviewPeriodFields<P extends { from: string; hasEnd: boolean; until?: string }>({
  period,
  initial,
  zone,
  onChange,
}: {
  period: P
  /** The recorded limits the fields start with. */
  initial?: { from?: string; until?: string }
  zone: string
  onChange: (value: P) => void
}) {
  const { t } = useTranslation()
  return (
    <div className="space-y-2">
      <ReviewTimeInput
        label={t('workshop.review.time.start')}
        zone={zone}
        initial={initial?.from}
        value={period.from}
        onChange={from => onChange({ ...period, from })}
      />
      <label className="flex items-center gap-2 text-sm">
        <input
          className="accent-accent-DEFAULT"
          type="checkbox"
          checked={period.hasEnd}
          onChange={event => {
            const hasEnd = event.target.checked
            onChange({ ...period, hasEnd, until: hasEnd ? initial?.until : undefined })
          }}
        />
        {t('workshop.review.time.addEnd')}
      </label>
      {period.hasEnd && (
        <ReviewTimeInput
          label={t('workshop.review.time.end')}
          zone={zone}
          initial={initial?.until}
          value={period.until ?? ''}
          onChange={until => onChange({ ...period, until })}
        />
      )}
    </div>
  )
}

export interface ReviewMountDraft extends ReviewMount {
  key: string
  hasEnd: boolean
}

/** One mounting of a list: its place and its period. */
export function ReviewMountFields({
  mount,
  inventory,
  type,
  zone,
  sourceId,
  onChange,
}: {
  mount: ReviewMountDraft
  inventory: readonly WorkshopRow[]
  type: string
  zone: string
  sourceId?: string
  onChange: (value: ReviewMountDraft) => void
}) {
  return (
    <div className="space-y-2">
      <ReviewPlaceFields
        place={mount}
        inventory={inventory}
        part={{ typeKey: type }}
        sourceId={sourceId}
        onChange={onChange}
      />
      <ReviewPeriodFields period={mount} zone={zone} onChange={onChange} />
    </div>
  )
}
