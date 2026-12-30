import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { formatDay } from './geodataLabels'
import { areaInputClass as inputClass } from './AreaFeatureFields'

interface Props {
  removeLater: boolean
  setRemoveLater: (value: boolean) => void
  removeDate: string
  setRemoveDate: (value: string) => void
  earliestRemoval: string
  removeDateValid: boolean
}

export function AreaRemovalFields({
  removeLater,
  setRemoveLater,
  removeDate,
  setRemoveDate,
  earliestRemoval,
  removeDateValid,
}: Props) {
  const { t } = useTranslation()
  const removeLaterId = useId()
  const removeDateId = useId()
  const removeHintId = useId()
  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
        <input
          id={removeLaterId}
          type="checkbox"
          className="shrink-0 accent-accent-DEFAULT"
          checked={removeLater}
          onChange={e => setRemoveLater(e.target.checked)}
        />
        <label htmlFor={removeLaterId}>{t('geodata.dialog.removeLater')}</label>
      </div>
      {removeLater && (
        <div className="space-y-1 pl-6">
          <div className="flex items-center gap-2">
            <label htmlFor={removeDateId} className="text-sm text-neutral-800 dark:text-neutral-200">
              {t('geodata.dialog.removeOn')}
            </label>
            <input
              id={removeDateId}
              type="date"
              min={earliestRemoval}
              value={removeDate}
              aria-invalid={!removeDateValid}
              aria-describedby={removeHintId}
              onChange={e => setRemoveDate(e.target.value)}
              className={inputClass}
            />
          </div>
          <p id={removeHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.dialog.removeLaterHint')}
          </p>
          {!removeDateValid && (
            <p role="alert" className="text-xs text-red-700 dark:text-red-400">
              {t('geodata.planned.dateInvalid', { date: formatDay(earliestRemoval) })}
            </p>
          )}
        </div>
      )}
    </div>
  )
}
