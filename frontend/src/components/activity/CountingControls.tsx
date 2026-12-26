import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'

import type { Activity, ActivityCounting } from '@/api/types'
import Toggle from '@/components/Toggle'
import { countingEditor } from '@/lib/activityCounting'

interface Props {
  activity: Activity
  isVirtual: boolean
  changes: Partial<ActivityCounting>
  onChange: (changes: Partial<ActivityCounting>) => void
}

export function CountingControls({ activity, isVirtual, changes, onChange }: Props) {
  const { t } = useTranslation()
  const id = useId()
  const { master, areas } = countingEditor(activity, changes, isVirtual)
  return (
    <div className="divide-y divide-neutral-200 dark:divide-neutral-700">
      <div className="flex items-center justify-between gap-3 pb-3">
        <div className="min-w-0">
          <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{t('counting.master')}</div>
          <div id={`${id}-master`} className="text-xs text-neutral-600 dark:text-neutral-400">
            {master.partial && <strong className="mr-2 text-accent-DEFAULT">{t('counting.partial')}</strong>}
            {t('counting.masterHint')}
          </div>
        </div>
        <Toggle
          checked={master.checked}
          disabled={master.disabled}
          aria-label={t('counting.master')}
          aria-describedby={`${id}-master`}
          onChange={checked => onChange(master.toggle(checked))}
        />
      </div>
      {areas.map(({ area, checked, disabled }) => {
        const label = t(`counting.areas.${area}.label`)
        const descriptionId = `${id}-${area}`
        return (
          <div key={area} className="flex items-center justify-between gap-3 py-2">
            <div className="min-w-0">
              <div className="text-sm text-neutral-800 dark:text-neutral-200">{label}</div>
              <div className="text-xs text-neutral-600 dark:text-neutral-400" id={descriptionId}>
                {t(`counting.areas.${area}.description`)}
                {area === 'heatmap' && isVirtual && <p>{t('counting.virtual')}</p>}
                {activity.counting_inherited?.[area]?.map(sourceId => (
                  <Link
                    key={sourceId}
                    to={`/activities/${sourceId}`}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="block w-fit text-accent-DEFAULT hover:underline"
                  >
                    {sourceId === activity.parent_id ? t('counting.parent') : t('counting.primary')}
                  </Link>
                ))}
              </div>
            </div>
            <Toggle
              size="sm"
              checked={checked}
              disabled={disabled}
              aria-label={label}
              aria-describedby={descriptionId}
              onChange={value => onChange({ ...changes, [area]: value })}
            />
          </div>
        )
      })}
    </div>
  )
}
