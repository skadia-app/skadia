import type { TFunction } from 'i18next'
import type { ServiceEvent } from '@/api/workshop'
import type { CareRow } from './types'

/** What an entry of the log says was done: its own words, else the work on an assembly, else the tasks it settled. */
export function workTitle(event: ServiceEvent, row: CareRow | undefined, language: string, t: TFunction) {
  const names = event.taskIds?.flatMap(id => row?.care?.definitions?.find(task => task.id === id)?.name ?? [])
  const tasks = names?.length ? new Intl.ListFormat(language).format(names) : undefined
  const title = event.description || (event.work && t(`workshop.history.actions.${event.work}`))
  if (title) return { title, tasks }
  return { title: tasks ?? t('workshop.care.status.workEntry') }
}
