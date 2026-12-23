import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { NumberField } from '../NumberField'
import { inputClass } from '../controls'
import { speedMisfit, typedSpeeds } from './rotationModel'

/** Asks for the number of speeds a part does not record yet; the answer is stored with the part. */
export function SpeedField({
  name,
  value,
  drive,
  required,
  onChange,
}: {
  name: string
  value: string
  /** The number of speeds the part has to match, if known. */
  drive?: number
  required?: boolean
  onChange: (value: string) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const speeds = typedSpeeds(value)
  const wrong = speedMisfit(speeds, drive, t)
  return (
    <div className="space-y-1 text-sm">
      <div className="flex items-center gap-2">
        <label htmlFor={id} className="font-medium">
          {t('workshop.rotation.speedField')}
        </label>
        <NumberField
          id={id}
          whole
          min={1}
          required={required}
          className={`${inputClass} max-w-20`}
          value={value}
          onChange={onChange}
          aria-label={t('workshop.rotation.speedsFor', { name })}
          aria-describedby={`${id}-help`}
          aria-invalid={!!wrong || (value !== '' && speeds === undefined)}
        />
      </div>
      <p
        id={`${id}-help`}
        role={wrong ? 'alert' : undefined}
        className={`text-xs ${wrong ? 'text-rose-700 dark:text-rose-300' : 'text-neutral-600 dark:text-neutral-400'}`}
      >
        {wrong ??
          t(drive === undefined ? 'workshop.rotation.speedStored' : 'workshop.rotation.speedStoredDrive', { drive })}
      </p>
    </div>
  )
}
