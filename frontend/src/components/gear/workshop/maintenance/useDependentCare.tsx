import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { mutedClass } from '../controls'
import {
  careDependents,
  settleDependents,
  type CareRecords,
  type DependentChoice,
  type RemovedCare,
} from './careDependents'
import { measurementText } from './conditionText'
import { fmtNumber } from '@/lib/format'

const choices: DependentChoice[] = ['keep', 'cancel']

/**
 * Asks what happens to the entries that depend on tasks and series about to be removed, and returns the resulting
 * changes. The result is missing until the entries are loaded.
 */
export function useDependentCare({
  removed,
  records,
  at,
  except,
}: {
  removed: RemovedCare
  records?: CareRecords
  /** The instant of the removal. */
  at: string
  /** An operation the caller changes itself. */
  except?: string
}) {
  const { t, i18n } = useTranslation()
  const [choice, setChoice] = useState<DependentChoice>('keep')
  const name = useId()
  if (!records) return { settled: undefined, operationIds: new Set<string>(), fields: null }

  const all = careDependents(removed, records)
  const dependents = {
    events: all.events.filter(event => !except || event.operationId !== except),
    points: all.points.filter(point => !except || point.operationId !== except),
  }
  const { events, points } = dependents
  // A reading that becomes a log entry keeps all its digits.
  const numbers = (value: number) => fmtNumber(value, { maximumFractionDigits: 6 }, i18n.language)
  const settled = settleDependents({
    removed,
    dependents,
    records,
    choice,
    at,
    readingText: (series, value) =>
      t('workshop.care.dependents.reading', {
        name: series.name,
        value: measurementText(value, series.unit, numbers, t),
      }),
  })
  // What cannot be settled leaves nothing to choose; the caller says so beside its button.
  const fields =
    !settled.fixed.length && events.length + points.length > 0 ? (
      <fieldset className="space-y-2">
        <legend className="mb-1 text-sm font-medium">{t('workshop.care.dependents.title')}</legend>
        {events.length > 0 && (
          <p className={mutedClass}>{t('workshop.care.dependents.work', { count: events.length })}</p>
        )}
        {points.length > 0 && (
          <p className={mutedClass}>{t('workshop.care.dependents.readings', { count: points.length })}</p>
        )}
        {choices.map(value => (
          <label key={value} className="flex items-start gap-2 text-sm">
            <input
              type="radio"
              name={name}
              className="mt-1 accent-accent-DEFAULT"
              checked={choice === value}
              onChange={() => setChoice(value)}
            />
            <span>
              {t(`workshop.care.dependents.${value}`)}
              {value === 'keep' && (
                <span className={`block ${mutedClass}`}>
                  {[events.length && 'keepWork', points.length && 'keepReadings']
                    .flatMap(key => (key ? [t(`workshop.care.dependents.${key}`)] : []))
                    .join(' ')}
                </span>
              )}
            </span>
          </label>
        ))}
        {settled.kept.length > 0 && (
          <p className={mutedClass}>{t('workshop.care.dependents.kept', { count: settled.kept.length })}</p>
        )}
      </fieldset>
    ) : null
  return {
    settled,
    /** The operations this decision covers, so that nothing else asks about them. */
    operationIds: new Set([...events, ...points].flatMap(entry => (entry.operationId ? [entry.operationId] : []))),
    fields,
  }
}
