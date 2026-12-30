// System and user task views share catalogue data and cancellation feedback.
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { TaskScope } from '@/api/tasks'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { DbJobsSection } from './adminTasks/DbJobsSection'
import { SystemTaskEditor, SystemTaskSchedules } from './adminTasks/SystemTaskSchedules'
import { TaskRunHistory } from './adminTasks/TaskRunHistory'
import { TaskSettingsSection } from './adminTasks/TaskSettingsSection'
import { TaskWorkerWarning, TaskWorkersSection, useTaskWorkers } from './adminTasks/TaskWorkersSection'
import { UserTasksPanel } from './adminTasks/UserTasksPanel'
import { useSystemTasks } from './adminTasks/useSystemTasks'
import { useTaskRunCancellation } from './adminTasks/useTaskRunHistory'

export default function AdminTasksSubTab() {
  const { t } = useTranslation()
  const [view, setView] = useState<TaskScope>('system')
  const system = useSystemTasks(view === 'system')
  const workers = useTaskWorkers()
  const cancel = useTaskRunCancellation()

  return (
    <div className="space-y-6">
      <TaskWorkerWarning workers={workers} />
      <Tabs value={view} onValueChange={value => setView(value as TaskScope)}>
        <TabsList aria-label={t('settings.adminTabs.tasks')}>
          <TabsTrigger value="system">{t('tasks.systemTasks.tab')}</TabsTrigger>
          <TabsTrigger value="user">{t('tasks.userTasks.tab')}</TabsTrigger>
        </TabsList>
        <TabsContent value="system" className="mt-4 space-y-6">
          <SystemTaskSchedules system={system} />
          <TaskRunHistory history={system.history} schedules={system.schedules} cancel={cancel}>
            <label className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300">
              <input
                type="checkbox"
                checked={system.includeHidden}
                onChange={e => system.setIncludeHidden(e.target.checked)}
              />
              {t('tasks.history.showMaintenance')}
            </label>
          </TaskRunHistory>
          <DbJobsSection />
          <TaskSettingsSection query={system.settingsQuery} affectedFor={system.affectedFor} />
          <TaskWorkersSection workers={workers} />
        </TabsContent>
        <TabsContent value="user" className="mt-4">
          <UserTasksPanel tasksByKey={system.tasksByKey} fallbackZone={system.windowZone} {...cancel} />
        </TabsContent>
      </Tabs>
      <SystemTaskEditor system={system} />
    </div>
  )
}
