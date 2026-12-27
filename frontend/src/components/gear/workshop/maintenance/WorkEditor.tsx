import { type ReactNode, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { recordedTime } from '../activityAnchors'
import { movedTo } from '../changeRequest'
import { compareChangeInstants, resolveChangeTime, type ChangeTimeContext } from '../changeTimeValue'
import { careService, eventLegacy, eventRef } from './commands'
import { CareForm, fieldClass, inputClass, mutedClass } from '../controls'
import { OpeningShareFields, openingShares, shareChanges, validShares, type ShareInput } from './OpeningShareFields'
import type { CareEditorRecords } from './useCareEditorRecords'
import type { CareChange, CareRow, MaintenanceProps } from './types'
import type { ServiceEvent } from '@/api/workshop'

interface WorkEditorProps extends Pick<MaintenanceProps, 'zone' | 'renderCostFields'>, CareEditorRecords {
  row: CareRow
  event?: ServiceEvent
  taskId?: string
  /** A past instant a new entry starts at; an edited event keeps its own time. */
  presetTime?: ChangeTimeContext['original']
  sharesPending?: ReactNode
  onReview: (changes: CareChange[]) => void
  onClose: () => void
}

export function WorkEditor({
  row,
  event,
  taskId,
  presetTime,
  zone,
  activities,
  operations,
  drifts,
  sharesPending,
  renderCostFields,
  onReview,
  onClose,
}: WorkEditorProps) {
  const { t } = useTranslation()
  const {
    options: { units },
  } = useUnitFormatters()
  const [shareInput, setShareInput] = useState<ShareInput>({})
  const [pickedNow, setPickedNow] = useState(() => new Date())
  const [time, setTime] = useState<ChangeTimeValue>({ mode: event || presetTime ? 'original' : 'now' })
  const [taskIds, setTaskIds] = useState<string[]>(event?.taskIds ?? (taskId ? [taskId] : []))
  const [description, setDescription] = useState(event?.description ?? '')
  const [notes, setNotes] = useState(event?.notes ?? '')
  const [costChanges, setCostChanges] = useState<CareChange[] | null>([])
  const definitions = row.care?.definitions ?? []
  const tasks = definitions.filter(
    task =>
      event?.taskIds?.includes(task.id) ||
      (!task.invalidDefinition &&
        !task.importedCompletion &&
        row.care?.tasks?.find(status => status.id === task.id)?.state !== 'completed'),
  )
  const timeContext = {
    zone,
    activities,
    original: event ? recordedTime(event, operations, drifts) : presetTime,
    operations: operations?.filter(op => op.id !== event?.operationId),
  }
  const now = time.mode === 'now' && renderCostFields ? pickedNow : undefined
  const resolved = resolveChangeTime(time, timeContext, now)
  const beginsBeforeTask = (at: string) =>
    definitions.some(
      task => !task.unknownStart && taskIds.includes(task.id) && compareChangeInstants(at, task.start) < 0,
    )
  const conditions = definitions.filter(task => taskIds.includes(task.id)).flatMap(task => task.conditions ?? [])
  const sharesSince = (since?: string) => openingShares({ row, conditions, since, units, operations }, shareInput)
  const shares = sharesSince(resolved.ok ? resolved.at : undefined)
  const validEntry = taskIds.length > 0 || !!description.trim() || !!notes.trim() || event?.distanceM !== undefined

  function problem() {
    if (!validEntry) return t('workshop.care.problems.work')
    if (!resolved.ok) return t('workshop.editor.errors.time')
    if (beginsBeforeTask(resolved.at)) return t('workshop.care.fields.beforeStart')
    if (!validShares(shares)) return t('workshop.care.problems.share')
    if (costChanges === null) return t('workshop.care.problems.costs')
  }

  return (
    <CareForm
      onClose={onClose}
      problem={problem()}
      onSubmit={submit => {
        submit.preventDefault()
        const confirmed = resolveChangeTime(time, timeContext, now)
        if (!confirmed.ok || problem() || costChanges === null || beginsBeforeTask(confirmed.at)) return
        const confirmedShares = sharesSince(confirmed.at)
        if (!validShares(confirmedShares)) return
        const changes = [
          careService(
            row.target,
            confirmed,
            {
              event: { taskIds, description: description.trim(), notes: notes.trim(), distanceM: event?.distanceM },
              legacy: event ? eventLegacy(event) : undefined,
            },
            event ? { supersedes: event.operationId } : { ref: eventRef },
          ),
          ...shareChanges(row.target, confirmed.at, confirmedShares),
          ...costChanges,
        ]
        // The cost fields need one instant while the form is open; the entry counts from the moment it is sent.
        onReview(now ? movedTo(changes, confirmed.at, new Date().toISOString()) : changes)
      }}
    >
      {tasks.length > 0 && (
        <fieldset className="space-y-2">
          <legend className="mb-1 text-sm font-medium">{t('workshop.care.fields.completedTasks')}</legend>
          {tasks.map(task => (
            <label key={task.id} className="flex items-start gap-2 text-sm">
              <input
                type="checkbox"
                className="mt-1 accent-accent-DEFAULT"
                checked={taskIds.includes(task.id)}
                onChange={change =>
                  setTaskIds(ids => (change.target.checked ? [...ids, task.id] : ids.filter(id => id !== task.id)))
                }
              />
              <span className="min-w-0 break-words">{task.name}</span>
            </label>
          ))}
        </fieldset>
      )}
      <p className={mutedClass}>
        {t(taskIds.length ? 'workshop.care.fields.resetSelected' : 'workshop.care.fields.freeEntry')}
      </p>
      <label className={fieldClass}>
        {t('workshop.care.fields.description')}
        <input className={inputClass} value={description} onChange={change => setDescription(change.target.value)} />
      </label>
      <label className={fieldClass}>
        {t('workshop.care.fields.notes')}
        <textarea className={inputClass} rows={2} value={notes} onChange={change => setNotes(change.target.value)} />
      </label>
      <ChangeTime
        value={time}
        onChange={value => {
          if (value.mode === 'now' && time.mode !== 'now') setPickedNow(new Date())
          setTime(value)
        }}
        allowDateOnly
        {...timeContext}
      />
      <OpeningShareFields
        shares={shares}
        units={units}
        pending={sharesPending}
        onChange={(metric, value) => setShareInput(fields => ({ ...fields, [metric]: value }))}
      />
      {/* The cost keeps what was entered while the time is being changed. */}
      {renderCostFields?.({
        target: row.target,
        at: resolved.ok ? resolved.at : '',
        eventRef: event?.id ?? eventRef,
        legacyEvent: event?.legacy,
        action: event ? 'edit' : 'create',
        setChanges: setCostChanges,
      })}
    </CareForm>
  )
}
