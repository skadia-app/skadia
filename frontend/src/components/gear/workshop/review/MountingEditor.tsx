import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopDirectSpan, WorkshopRow } from '@/api/workshop'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { compareChangeInstants, isPastInstant } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { partTypeOptions } from '../editor/catalog'
import { partTypeLabel } from '../partPresentation'
import { inlineLinkClass, inputClass, CareForm } from '../controls'
import { holderOf, lookup, nameOf } from '../rows'
import { ReviewPeriodFields, ReviewPlaceFields, ReviewTimeInput } from './ReviewInputs'
import { hasReviewPosition, reviewPosition, type ReviewPlace, type ReviewPart } from './reviewPosition'
import { mountingChange, retypeChange } from './reviewModel'
import type { ReviewStart } from './reviewTypes'
import { WorkshopDialog } from '../WorkshopDialog'

/** Name of the action everywhere it is offered, with the part it concerns. */
export function useMountingTitle() {
  const { t } = useTranslation()
  return (row: WorkshopRow, recorded?: WorkshopDirectSpan) =>
    t(recorded ? 'workshop.review.mounting.correctTitle' : 'workshop.review.mounting.addTitle', { name: nameOf(row) })
}

function periodProblem(period: { from: string; hasEnd: boolean; until?: string }, typeFrom?: string) {
  if (!isPastInstant(period.from)) return 'workshop.review.problems.start'
  if (period.hasEnd) {
    if (!period.until || !isPastInstant(period.until)) return 'workshop.review.problems.end'
    if (compareChangeInstants(period.until, period.from) <= 0) return 'workshop.review.mounting.reversed'
  }
  if (typeFrom !== undefined && !isPastInstant(typeFrom)) return 'workshop.review.problems.typeSince'
  if (typeFrom !== undefined && compareChangeInstants(typeFrom, period.from) > 0)
    return 'workshop.review.mounting.typeLate'
}

/**
 * States where a part really was: a mounting nobody recorded, or other limits or another place for a recorded one.
 * The preview then shows which entries change and what every mounting counts.
 */
export function MountingEditor({
  row,
  gearId = '',
  recorded,
  initialAt,
  zone,
  inventory,
  onClose,
  onReview,
}: {
  row: WorkshopRow
  /** Equipment the place starts with. */
  gearId?: string
  /** The recorded mounting to correct. */
  recorded?: WorkshopDirectSpan
  initialAt?: string
  zone: string
  inventory: readonly WorkshopRow[]
  onClose: () => void
  onReview: ReviewStart
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const id = useId()
  const title = useMountingTitle()(row, recorded)
  const types = partTypeOptions(schema, language, t, row.typeKey)
  const known = types.some(type => type.key === row.typeKey)
  const [typeKey, setTypeKey] = useState(known ? row.typeKey : '')
  // An unknown type is settled first; a known one only shows until it is to be changed.
  const [typing, setTyping] = useState(!known)
  const [typeSince, setTypeSince] = useState<'mounting' | 'date'>('mounting')
  const [typeAt, setTypeAt] = useState('')
  const retyped = typeKey !== row.typeKey
  const typed = (key: string): ReviewPart => (key === row.typeKey ? row : { typeKey: key })
  const part = typed(typeKey)
  const [place, setPlace] = useState<ReviewPlace>(() => {
    if (recorded) {
      const { gearId = '', parentId, slot = '', bikePosition } = recorded
      return { gearId, parentId, slot, bikePosition }
    }
    const holder = lookup(inventory, holderOf({ gearId }))
    return { gearId, ...reviewPosition(schema, holder, part, inventory).selection }
  })
  const initial = { from: recorded?.start ?? initialAt, until: recorded?.end }
  const [period, setPeriod] = useState({
    from: initial.from ?? '',
    until: initial.until,
    hasEnd: !!initial.until,
  })
  const [separate, setSeparate] = useState(false)
  const holder = lookup(inventory, holderOf(place))
  const samePlace =
    !!recorded &&
    !retyped &&
    place.gearId === (recorded.gearId ?? '') &&
    place.parentId === recorded.parentId &&
    place.slot === (recorded.slot ?? '') &&
    place.bikePosition === recorded.bikePosition
  const typeFrom = typeSince === 'date' ? typeAt : period.from
  const dateProblem = periodProblem(period, retyped ? typeFrom : undefined)
  function findProblem() {
    if (!typeKey) return 'workshop.editor.errors.type'
    if (!holder) return 'workshop.editor.errors.parent'
    // Date corrections can keep a place even when the current layout no longer offers it.
    if (!samePlace && !hasReviewPosition(schema, part, place, holder)) return 'workshop.editor.errors.slot'
    if (dateProblem) return dateProblem
    if (
      samePlace &&
      compareChangeInstants(period.from, recorded.start) === 0 &&
      (period.until ?? '') === (recorded.end ?? '')
    )
      return 'workshop.editor.errors.unchanged'
  }
  const problem = findProblem()
  const presumed = !recorded && inventory.find(item => item.target.id === row.today.presumedGearId)
  const recordedHolder = recorded && lookup(inventory, holderOf(recorded))
  const instant = (at: string) => formatChangeInstant(at, i18n.language, zone, { dayAtMidnight: true })

  function submit() {
    if (problem) return
    onReview(
      [
        ...(retyped ? [retypeChange(row.target, typeKey, typeFrom)] : []),
        mountingChange(row.target, {
          ...place,
          from: period.from,
          until: period.hasEnd ? period.until : undefined,
          recordedStart: recorded?.start,
          separate: !!recorded && separate,
        }),
      ],
      onClose,
    )
  }

  return (
    <WorkshopDialog title={title} onClose={onClose}>
      <CareForm
        problem={problem && t(problem)}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          submit()
        }}
      >
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {recorded
            ? t('workshop.review.mounting.recorded', {
                place: recordedHolder ? nameOf(recordedHolder) : t('workshop.changes.targets.other'),
                period: `${instant(recorded.start)} – ${recorded.end ? instant(recorded.end) : t('workshop.header.today')}`,
              })
            : presumed
              ? t('workshop.review.mounting.presumed', { gear: presumed.name })
              : t('workshop.review.mounting.explain')}
        </p>
        {!typing && (
          <p className="flex flex-wrap items-baseline gap-x-2 text-sm">
            <span className="font-medium">{t('workshop.review.mounting.type')}</span>
            {partTypeLabel(schema, row, language)}
            <button type="button" className={inlineLinkClass} onClick={() => setTyping(true)}>
              {t('workshop.review.mounting.changeType')}
            </button>
          </p>
        )}
        {typing && (
          <div className="grid gap-x-3 gap-y-2 sm:grid-cols-2">
            <div className="grid content-start gap-1 text-sm font-medium">
              <label htmlFor={`${id}-type`}>{t('workshop.review.mounting.type')}</label>
              <SearchableEnumInput
                id={`${id}-type`}
                compact
                options={types}
                value={typeKey}
                placeholder={t('gearPages.form.searchType')}
                onChange={key => {
                  setTypeKey(key)
                  setPlace({
                    ...place,
                    ...reviewPosition(schema, holder, typed(key), inventory, place.slot).selection,
                  })
                }}
              />
              {!known && (
                <span className="wrap-anywhere text-xs font-normal text-neutral-600 dark:text-neutral-400">
                  {t('workshop.review.unproven.original', { text: row.typeKey })}
                </span>
              )}
            </div>
            {retyped && (
              <label className="grid content-start gap-1 text-sm font-medium">
                {t('workshop.review.mounting.typeSince')}
                <select
                  className={inputClass}
                  value={typeSince}
                  onChange={event => setTypeSince(event.target.value === 'date' ? 'date' : 'mounting')}
                >
                  <option value="mounting">{t('workshop.review.mounting.sinceMounting')}</option>
                  <option value="date">{t('workshop.review.mounting.sinceDate')}</option>
                </select>
              </label>
            )}
          </div>
        )}
        {retyped && typeSince === 'date' && (
          <ReviewTimeInput
            label={t('workshop.review.mounting.typeSince')}
            zone={zone}
            initial={typeAt}
            value={typeAt}
            onChange={setTypeAt}
          />
        )}
        <ReviewPlaceFields
          place={place}
          inventory={inventory}
          part={part}
          sourceId={row.target.id}
          assemblies
          onChange={setPlace}
        />
        <ReviewPeriodFields period={period} initial={initial} zone={zone} onChange={setPeriod} />
        {recorded && (
          <fieldset className="space-y-1.5 text-sm">
            <legend className="mb-1 font-medium">{t('workshop.review.mounting.neighbours')}</legend>
            {[false, true].map(value => (
              <label key={String(value)} className="flex items-baseline gap-2">
                <input
                  type="radio"
                  name={`${id}-neighbours`}
                  className="accent-accent-DEFAULT"
                  checked={separate === value}
                  onChange={() => setSeparate(value)}
                />
                {t(value ? 'workshop.review.mounting.gap' : 'workshop.review.mounting.together')}
              </label>
            ))}
          </fieldset>
        )}
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {t(period.hasEnd ? 'workshop.review.mounting.preview' : 'workshop.review.mounting.previewOpen', { zone })}
        </p>
      </CareForm>
    </WorkshopDialog>
  )
}
