import { X } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useWorkshop } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { fieldClass, inputClass, mutedClass, PrimaryAction, secondaryClass } from '../controls'
import { positionLabels } from '../positionLabels'
import { validWorkshopDates } from '../selection'
import { workshopDay } from '../dates'
import { PartComparison } from './WorkshopComparisonsParts'
import { Periods, useDaySpan } from './WorkshopComparisonsPeriods'
import { ComparisonState } from './WorkshopComparisonsReading'
import { subjectGroups, useComponentTypeLabel } from './WorkshopComparisonsSubjects'
import { useRowNames } from '../equipmentNames'
import type { CostQuerySelection, WorkshopComparisonsProps } from './types'
import { targetKey } from '../rows'

/** The periods and subject of a comparison the person asked for, kept apart from the page-wide usage range. */
type Compared = Required<Pick<CostQuerySelection, 'from' | 'through' | 'secondFrom' | 'secondThrough'>> &
  Pick<CostQuerySelection, 'gear' | 'part'>

/** Two periods of one piece of equipment or part, and the lives of parts of the same type. */
export function WorkshopComparisons(props: WorkshopComparisonsProps) {
  // A different equipment starts a fresh comparison; the page range never changes because of one.
  return <Comparisons key={props.query.gear ?? ''} {...props} />
}

function Comparisons(props: WorkshopComparisonsProps) {
  const { t } = useTranslation()
  // A result belongs to the subject and periods it was asked for; editing any of them takes it away.
  const [compared, setCompared] = useState<Compared | null>(() => comparedFrom(props.query))
  const local = useWorkshop({ view: 'compare', ...compared, position: props.query.position }, !!compared)
  const periods = compared ? local.data?.costs?.periods : undefined
  return (
    <div className="space-y-8">
      {props.query.position && <PositionFilter {...props} position={props.query.position} />}
      <section className="space-y-5">
        <h3 className="text-lg font-semibold">{t('workshop.costs.comparison.title')}</h3>
        <PeriodEditor {...props} onCompare={setCompared} onEdit={() => setCompared(null)} />
        {compared && <ComparisonState query={local} />}
        {periods?.length === 2 && <Periods first={periods[0]} second={periods[1]} />}
      </section>
      <PartComparison {...props} />
    </div>
  )
}

/** The position an address limits the comparisons to, with a way to take it away. */
function PositionFilter({ rows, position, onPositionClear }: WorkshopComparisonsProps & { position: string }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const label = positionLabels(rows, schema, supportedLanguageFrom(i18n.language))(position)
  return (
    <button type="button" className={secondaryClass} onClick={onPositionClear}>
      <span className="min-w-0 wrap-anywhere">
        {t('workshop.costs.comparison.positionFilter', { position: label })}
      </span>
      <X className="size-4 shrink-0" aria-hidden="true" />{' '}
      <span className="sr-only">{t('workshop.costs.comparison.clearPosition')}</span>
    </button>
  )
}

/** The comparison an address already asks for in full. */
function comparedFrom({ gear, part, from, through, secondFrom, secondThrough }: CostQuerySelection): Compared | null {
  if (!gear && !part) return null
  if (!from || !through || !secondFrom || !secondThrough) return null
  if (!validWorkshopDates(from, through) || !validWorkshopDates(secondFrom, secondThrough)) return null
  return { gear, part, from, through, secondFrom, secondThrough }
}

function PeriodEditor({
  query,
  rows,
  zone,
  onCompare,
  onEdit,
}: WorkshopComparisonsProps & { onCompare: (compared: Compared) => void; onEdit: () => void }) {
  const { t, i18n } = useTranslation()
  const typeLabel = useComponentTypeLabel()
  const [target, setTarget] = useState(query.part ? `part:${query.part}` : query.gear ? `gear:${query.gear}` : '')
  const [from, setFrom] = useState(query.from ?? '')
  const [through, setThrough] = useState(query.through ?? '')
  const [secondFrom, setSecondFrom] = useState(query.secondFrom ?? '')
  const [secondThrough, setSecondThrough] = useState(query.secondThrough ?? '')
  const problem = !target
    ? t('workshop.costs.problems.subject')
    : !from || !through || !secondFrom || !secondThrough
      ? t('workshop.costs.comparison.chooseDates')
      : !validWorkshopDates(from, through) || !validWorkshopDates(secondFrom, secondThrough)
        ? t('workshop.range.invalidRange')
        : undefined
  const selected = rows.find(row => targetKey(row.target) === target)?.target
  const subjectName = useRowNames(rows)

  /** 1 January until today and the same days a year earlier. */
  function yearToDate() {
    const current = workshopDay(zone)
    const year = Number(current.slice(0, 4))
    const previousYear = String(year - 1).padStart(4, '0')
    const previous = `${previousYear}${current.slice(4)}`
    setFrom(`${year}-01-01`)
    setThrough(current)
    setSecondFrom(`${previousYear}-01-01`)
    setSecondThrough(current.endsWith('-02-29') ? `${previousYear}-02-28` : previous)
    onEdit()
  }

  return (
    <form
      className="space-y-3 rounded-xl border border-neutral-200 p-3 dark:border-neutral-800"
      onChange={onEdit}
      onSubmit={event => {
        event.preventDefault()
        if (problem) return
        const [, id] = target.split(':')
        const isPart = selected?.kind === 'part' || target.startsWith('part:')
        onCompare({
          gear: isPart ? query.gear : id,
          part: isPart ? id : undefined,
          from,
          through,
          secondFrom,
          secondThrough,
        })
      }}
    >
      <div className="flex flex-wrap items-end justify-between gap-2">
        <label className={fieldClass}>
          {t('workshop.costs.fields.subject')}
          <select className={inputClass} value={target} onChange={event => setTarget(event.target.value)} required>
            <option value="">{t('workshop.costs.comparison.chooseTarget')}</option>
            {!!target && !selected && <option value={target}>{t('workshop.costs.comparison.currentSubject')}</option>}
            {subjectGroups(rows, typeLabel, t, i18n.language).map(group => (
              <optgroup key={group.key} label={group.label}>
                {group.rows.map(row => (
                  <option key={targetKey(row.target)} value={targetKey(row.target)}>
                    {subjectName(row)}
                  </option>
                ))}
              </optgroup>
            ))}
          </select>
        </label>
        <button type="button" className={secondaryClass} onClick={yearToDate}>
          {t('workshop.costs.comparison.yearToDate')}
        </button>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <PeriodFields
          label={t('workshop.costs.comparison.first')}
          from={from}
          through={through}
          onFrom={setFrom}
          onThrough={setThrough}
        />
        <PeriodFields
          label={t('workshop.costs.comparison.second')}
          from={secondFrom}
          through={secondThrough}
          onFrom={setSecondFrom}
          onThrough={setSecondThrough}
        />
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <PrimaryAction problem={problem} label={t('workshop.costs.comparison.apply')} />
      </div>
    </form>
  )
}

function PeriodFields({
  label,
  from,
  through,
  onFrom,
  onThrough,
}: {
  label: string
  from: string
  through: string
  onFrom: (date: string) => void
  onThrough: (date: string) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const span = useDaySpan('long')
  return (
    <fieldset className="min-w-0" aria-describedby={id}>
      <legend className="mb-1 text-sm font-medium">{label}</legend>
      <div className="grid gap-2 min-[450px]:grid-cols-2">
        <label className={fieldClass}>
          {t('workshop.range.from')}
          <input
            required
            className={inputClass}
            type="date"
            value={from}
            onChange={event => onFrom(event.target.value)}
          />
        </label>
        <label className={fieldClass}>
          {t('workshop.range.through')}
          <input
            required
            className={inputClass}
            type="date"
            value={through}
            onChange={event => onThrough(event.target.value)}
          />
        </label>
      </div>
      {/* The browser may show its own language and order in the fields; this line settles the dates. */}
      <p id={id} className={`${mutedClass} mt-1`}>
        {validWorkshopDates(from, through) && span(from, through)}
      </p>
    </fieldset>
  )
}
