import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { measurementText, measurementNumber } from './maintenance/conditionText'
import { defaultsForType } from './catalog/defaults'
import { formatPartAge, partAgeBasis } from './partAge'

/**
 * The latest reading of a part's rotation measurement, such as chain
 * elongation, with its label; undefined until one is recorded.
 */
function useRotationReading(row: WorkshopRow) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const defaults = row.definition?.defaults ?? row.identity?.definition.defaults ?? defaultsForType(schema, row.typeKey)
  const key = defaults.rotationMeasurement
  const status = key ? row.care?.measurements?.find(item => item.key === key && item.latest) : undefined
  if (!status?.latest) return undefined
  const label =
    row.care?.series?.find(item => item.id === status.id)?.name ??
    localizeString(defaults.measurements?.find(item => item.key === key)?.labels, language)
  const number = measurementNumber(i18n.language)
  const value = measurementText(status.latest.value, status.unit, number, t)
  return { label, value, warning: status.warning }
}

/** Short facts of a list row: the part's age and its latest rotation reading. */
export function PartFacts({ row, zone }: { row: WorkshopRow; zone: string }) {
  const { t, i18n } = useTranslation()
  const reading = useRotationReading(row)
  const age = row.target.kind === 'part' && row.age ? formatPartAge(row.age, zone, t) : undefined
  if (!age && !reading) return null
  return (
    <>
      {age && row.age && (
        <span title={partAgeBasis(row.age, i18n.language, t)}>{t('workshop.parts.age.label', { age })}</span>
      )}
      {reading && (
        <span className={reading.warning ? 'text-rose-700 dark:text-rose-300' : undefined}>
          {reading.label
            ? t('workshop.parts.latestReading', { name: reading.label, value: reading.value })
            : reading.value}
        </span>
      )}
    </>
  )
}
