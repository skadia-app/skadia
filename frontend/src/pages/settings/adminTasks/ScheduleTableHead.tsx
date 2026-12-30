import { useTranslation } from 'react-i18next'
import { thClass } from './TaskDisplay'

export function ScheduleTableHead({ showOwner = false }: { showOwner?: boolean }) {
  const { t } = useTranslation()
  return (
    <thead className="bg-neutral-50 dark:bg-neutral-800/50">
      <tr>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.name')}
        </th>
        {showOwner && (
          <th scope="col" className={thClass}>
            {t('tasks.userTasks.owner')}
          </th>
        )}
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.schedule')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.nextRun')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.lastRun')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.result')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.actions')}
        </th>
      </tr>
    </thead>
  )
}
