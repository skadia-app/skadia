import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { type EffectiveGearSchema, useGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, offered } from '@/lib/gearSchemaHelpers'
import { compareChangeInstants, isPastInstant, resolveLocalInstant } from '../changeTimeValue'
import { layoutOf } from '../editor/catalog'
import type { BikeSides } from '../editor/bikePositions'
import { BikeSide } from '../editor/PositionFields'
import { hasReviewPosition, reviewPosition, type ReviewPlace } from './reviewPosition'
import { bikeMountPositionLabel, partTypeLabel, slotLabel } from '../partPresentation'
import { inputClass, CareForm } from '../controls'
import { partInstant, changeLocalFields } from '../dates'
import { usePlaceLabel } from '../usePlaceLabel'
import { useRecords } from '../useRecords'
import { confirmed, nameOf, holderOf, lookup } from '../rows'
import { awaitsType } from './ProposalEditor'
import { ReviewTimeInput } from './ReviewInputs'
import { mountingChange, retypeChange, reviewChange } from './reviewModel'
import type { ReviewStart } from './reviewTypes'
import type { WorkshopRow } from '@/api/workshop'
import { Loading } from '../readState'
import { WorkshopDialog } from '../WorkshopDialog'

interface StartEditorProps {
  gear: WorkshopRow
  zone: string
  inventory: readonly WorkshopRow[]
  onClose: () => void
  onReview: ReviewStart
}

/**
 * The common start of equipment: its type, its status and the parts that were on it from then on, in one preview.
 * The earliest documented use is suggested; entries after the start stay as they are.
 */
export function StartEditor(props: StartEditorProps) {
  const { t } = useTranslation()
  const { gear, zone, onClose } = props
  // Evidence is listed from the earliest activity on.
  const evidence = useRecords({ view: 'equipment', gear: gear.target.id, section: 'evidence', limit: 1 })
  const earliest = evidence.view?.evidence?.[0]?.startedAt
  return (
    <WorkshopDialog title={t('workshop.review.start.title', { name: gear.name })} onClose={onClose}>
      {evidence.pending ? (
        <Loading text={t('workshop.review.loading')} />
      ) : (
        <StartForm {...props} earliest={earliest} suggestion={earliest && localDayStart(earliest, zone)} />
      )}
    </WorkshopDialog>
  )
}

function localDayStart(at: string, zone: string) {
  const day = resolveLocalInstant(changeLocalFields(zone, new Date(at)).date, '', zone)
  return day.ok ? day.at : undefined
}

/** A part that can start with the equipment: one whose mounting is unclear, or one recorded as mounted later. */
interface Candidate {
  row: WorkshopRow
  slots: { key: string; label: string }[]
  selection: Pick<ReviewPlace, 'slot' | 'bikePosition'>
  sides?: BikeSides
  /** Start of the recorded mounting that would begin earlier. */
  since?: string
}

function candidates(
  schema: EffectiveGearSchema,
  language: ReturnType<typeof supportedLanguageFrom>,
  gear: WorkshopRow,
  inventory: readonly WorkshopRow[],
  choices: Readonly<Record<string, Candidate['selection']>>,
): Candidate[] {
  return inventory.flatMap<Candidate>(row => {
    if (row.target.kind !== 'part' || !confirmed(row)) return []
    if (row.today.presumedGearId === gear.target.id) {
      const choice = choices[row.target.id]
      const { slots, sides, selection } = reviewPosition(
        schema,
        gear,
        row,
        inventory,
        choice?.slot,
        choice?.bikePosition,
      )
      return [
        {
          row,
          sides,
          selection,
          slots: slots.map(slot => ({ key: slot.key, label: slotLabel(schema, slot, language) })),
        },
      ]
    }
    const { gearId, directSince, slot = '', bikePosition } = row.today
    return gearId === gear.target.id && directSince
      ? [{ row, slots: [], since: directSince, selection: { slot, bikePosition } }]
      : []
  })
}

function StartForm({
  gear,
  zone,
  inventory,
  onClose,
  onReview,
  earliest,
  suggestion,
}: StartEditorProps & { earliest?: string; suggestion?: string }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const placeLabel = usePlaceLabel(inventory)
  function recordedPlace(row: WorkshopRow) {
    if (!row.today.bikePosition) return placeLabel(row.today.slot, nameOf(row))
    const holder = lookup(inventory, holderOf(row.today))
    return bikeMountPositionLabel(row.today, holder && layoutOf(schema, holder), language, schema)
  }
  const [at, setAt] = useState(suggestion ?? '')
  const [typeKey, setTypeKey] = useState(gear.typeKey)
  const [active, setActive] = useState(true)
  const [chosen, setChosen] = useState<ReadonlySet<string>>(new Set())
  const [choices, setChoices] = useState<Readonly<Record<string, Candidate['selection']>>>({})
  const types = offered(schema.gearTypes, gear.typeKey)
  const parts = candidates(schema, language, gear, inventory, choices).filter(
    part => !part.since || (!!at && compareChangeInstants(part.since, at) > 0),
  )
  const untyped = inventory.filter(row => awaitsType(row) && row.today.presumedGearId === gear.target.id).length
  const placed = ({ since, row, selection }: Candidate) => !!since || hasReviewPosition(schema, row, selection)
  const selected = parts.filter(part => chosen.has(part.row.target.id))
  const selectable = parts.filter(placed)
  const retyped = typeKey !== gear.typeKey
  function findProblem() {
    if (!isPastInstant(at)) return 'start'
    if (!typeKey) return 'gearType'
    if (!retyped && !active && !selected.length) return 'nothing'
    if (!selected.every(placed)) return 'positions'
  }
  const problem = findProblem()
  const date = (value: string) => partInstant(value, zone, i18n.language)

  function toggle(ids: readonly string[], value: boolean) {
    setChosen(current => {
      const next = new Set(current)
      for (const id of ids) {
        if (value) next.add(id)
        else next.delete(id)
      }
      return next
    })
  }

  function submit() {
    if (problem) return
    onReview(
      [
        ...(retyped ? [retypeChange(gear.target, typeKey, at)] : []),
        ...(active ? [reviewChange('status', gear.target, { state: 'active' }, at)] : []),
        ...selected.map(part =>
          mountingChange(part.row.target, {
            gearId: gear.target.id,
            parentId: part.since ? part.row.today.parentId : undefined,
            ...part.selection,
            from: at,
            recordedStart: part.since,
          }),
        ),
      ],
      onClose,
    )
  }

  return (
    <CareForm
      problem={problem && t(`workshop.review.problems.${problem}`)}
      onClose={onClose}
      onSubmit={event => {
        event.preventDefault()
        submit()
      }}
    >
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.review.start.explain')}</p>
      <ReviewTimeInput
        label={t('workshop.review.time.start')}
        zone={zone}
        initial={suggestion}
        value={at}
        onChange={setAt}
      />
      <p className="text-xs text-neutral-600 dark:text-neutral-400">
        {earliest
          ? t('workshop.review.start.earliest', { date: date(earliest) })
          : t('workshop.review.start.noEvidence')}
      </p>
      <label className="grid gap-1 text-sm font-medium">
        {t('workshop.review.start.type')}
        <select className={inputClass} value={typeKey} onChange={event => setTypeKey(event.target.value)}>
          {!types.some(type => type.key === gear.typeKey) && <option value={gear.typeKey}>{gear.typeKey}</option>}
          {types.map(type => (
            <option value={type.key} key={type.key}>
              {gearSchemaLabel(type, language)}
            </option>
          ))}
        </select>
      </label>
      <label className="flex items-baseline gap-2 text-sm">
        <input
          type="checkbox"
          className="accent-accent-DEFAULT"
          checked={active}
          onChange={event => setActive(event.target.checked)}
        />
        {t('workshop.review.start.active')}
      </label>
      {(parts.length > 0 || untyped > 0) && (
        <fieldset className="text-sm">
          <legend className="font-medium">{t('workshop.review.start.parts')}</legend>
          {selectable.length > 1 && (
            <label className="mt-1 flex items-center gap-2 text-xs">
              <input
                type="checkbox"
                className="accent-accent-DEFAULT"
                checked={selectable.every(part => chosen.has(part.row.target.id))}
                onChange={event =>
                  toggle(
                    selectable.map(part => part.row.target.id),
                    event.target.checked,
                  )
                }
              />
              {t('workshop.review.start.all')}
            </label>
          )}
          <ul className="mt-1 divide-y divide-neutral-200 dark:divide-neutral-800">
            {parts.map(part => {
              const { row, since, selection, sides } = part
              const id = row.target.id
              const name = nameOf(row)
              return (
                <li
                  key={id}
                  className="grid gap-x-3 gap-y-1 py-2 sm:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] sm:items-center"
                >
                  <label className="flex min-w-0 items-baseline gap-2">
                    <input
                      type="checkbox"
                      className="accent-accent-DEFAULT"
                      checked={chosen.has(id)}
                      disabled={!since && !part.slots.length}
                      onChange={event => toggle([id], event.target.checked)}
                    />
                    <span className="min-w-0 wrap-anywhere">
                      {name}
                      <span className="block text-xs text-neutral-600 dark:text-neutral-400">
                        {since
                          ? t('workshop.review.start.recorded', { date: date(since) })
                          : partTypeLabel(schema, row, language)}
                      </span>
                    </span>
                  </label>
                  {since ? (
                    <span className="text-xs text-neutral-600 dark:text-neutral-400">{recordedPlace(row)}</span>
                  ) : part.slots.length ? (
                    <div className="grid gap-2">
                      <select
                        className={inputClass}
                        aria-label={t('workshop.review.start.positionOf', { name })}
                        value={selection.slot}
                        onChange={event =>
                          setChoices({
                            ...choices,
                            [id]: {
                              slot: event.target.value,
                              bikePosition: sides ? selection.bikePosition : undefined,
                            },
                          })
                        }
                      >
                        <option value="">{t('workshop.review.select')}</option>
                        {part.slots.map(slot => (
                          <option key={slot.key} value={slot.key}>
                            {slot.label}
                          </option>
                        ))}
                      </select>
                      {sides && (
                        <BikeSide
                          sides={sides}
                          value={selection.bikePosition}
                          onChange={bikePosition => setChoices({ ...choices, [id]: { ...selection, bikePosition } })}
                        />
                      )}
                    </div>
                  ) : (
                    <span className="text-xs text-neutral-600 dark:text-neutral-400">
                      {t('workshop.review.start.noPosition')}
                    </span>
                  )}
                </li>
              )
            })}
          </ul>
          {untyped > 0 && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t('workshop.review.start.untyped', { count: untyped })}
            </p>
          )}
        </fieldset>
      )}
    </CareForm>
  )
}
