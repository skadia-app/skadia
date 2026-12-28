import { useTranslation } from 'react-i18next'

export function CompletedTaskFields({
  tasks,
  selected,
  onChange,
}: {
  tasks: readonly { id: string; name: string }[]
  selected: readonly string[]
  onChange: (ids: string[]) => void
}) {
  const { t } = useTranslation()
  if (!tasks.length) return null
  return (
    <fieldset className="space-y-2">
      <legend className="mb-1 text-sm font-medium">{t('workshop.care.fields.completedTasks')}</legend>
      {tasks.map(task => (
        <label key={task.id} className="flex items-start gap-2 text-sm">
          <input
            type="checkbox"
            className="mt-1 accent-accent-DEFAULT"
            checked={selected.includes(task.id)}
            onChange={event =>
              onChange(event.target.checked ? [...selected, task.id] : selected.filter(id => id !== task.id))
            }
          />
          <span className="min-w-0 break-words">{task.name}</span>
        </label>
      ))}
    </fieldset>
  )
}
