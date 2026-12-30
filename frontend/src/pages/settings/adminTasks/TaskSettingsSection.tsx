import { useId, useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  TASK_SETTINGS_KEY,
  fetchTaskSettings,
  putTaskSettings,
  type MaintenanceWindow,
  type TaskSchedule,
  type TaskSettings,
} from '@/api/tasks'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { describeTiming, getTaskApiErrorText, getTaskLabel } from '@/lib/taskLabels'
import { isValidWindow, supportedTimeZones } from '@/lib/taskSchedule'

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'

interface SettingsFormProps {
  settings: TaskSettings
  affectedFor: (window: MaintenanceWindow, zone: string) => TaskSchedule[]
  /** Zone a timing without its own is shown in. */
  fallbackZone: string
  onSaved: (settings: TaskSettings) => void
}

function sameSettings(a: TaskSettings, b: TaskSettings): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}

function useTaskSettingsDraft({ settings, onSaved }: Pick<SettingsFormProps, 'settings' | 'onSaved'>) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [draft, setDraft] = useState<TaskSettings>(settings)
  // The server state the draft was started from: a refetch with other data
  // (another admin saved) replaces the draft only while it has no edits.
  const [base, setBase] = useState<TaskSettings>(settings)
  const [saving, setSaving] = useState(false)

  if (!sameSettings(settings, base)) {
    setBase(settings)
    if (sameSettings(draft, base)) setDraft(settings)
  }

  const win = draft['tasks.maintenance_window']
  // The server rejects equal times also for a window that is switched off.
  const windowInvalid = !isValidWindow(win)
  const disk = draft['tasks.min_free_disk_gb']
  const diskInvalid = !Number.isInteger(disk) || disk < 0
  const limit = draft['tasks.geodata_max_runtime_hours']
  const limitInvalid = !Number.isInteger(limit) || limit < 0 || limit > 720
  const invalid = windowInvalid || diskInvalid || limitInvalid

  function setWindow(patch: Partial<MaintenanceWindow>) {
    setDraft(prev => ({ ...prev, 'tasks.maintenance_window': { ...prev['tasks.maintenance_window'], ...patch } }))
  }

  async function save() {
    if (invalid) return
    setSaving(true)
    try {
      const saved = (await putTaskSettings(draft)) ?? draft
      addToast({ type: 'success', title: t('tasks.settings.saved') })
      setBase(saved)
      setDraft(saved)
      onSaved(saved)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.settings.saveFailed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setSaving(false)
    }
  }

  return {
    draft,
    setDraft,
    saving,
    win,
    windowInvalid,
    disk,
    diskInvalid,
    limit,
    limitInvalid,
    invalid,
    setWindow,
    save,
  }
}

function TaskSettingsForm({ settings, affectedFor, fallbackZone, onSaved }: SettingsFormProps) {
  const { t } = useTranslation()
  const idBase = useId()
  const {
    draft,
    setDraft,
    saving,
    win,
    windowInvalid,
    disk,
    diskInvalid,
    limit,
    limitInvalid,
    invalid,
    setWindow,
    save,
  } = useTaskSettingsDraft({ settings, onSaved })
  const zones = useMemo(() => supportedTimeZones(draft['tasks.timezone']), [draft['tasks.timezone']])
  const affected = win.enabled && !windowInvalid ? affectedFor(win, draft['tasks.timezone']) : []

  const hintClass = 'mt-1 text-xs text-neutral-500 dark:text-neutral-400'
  const labelClass = 'block text-sm font-medium text-neutral-800 dark:text-neutral-200'
  const errorClass = 'mt-1 text-xs text-red-600 dark:text-red-400'

  return (
    <div className="space-y-5">
      <div>
        <label htmlFor={`${idBase}-tz`} className={labelClass}>
          {t('tasks.settings.timezone')}
        </label>
        <select
          id={`${idBase}-tz`}
          className={`${inputClass} mt-1`}
          value={draft['tasks.timezone']}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.timezone': e.target.value }))}
        >
          {zones.map(z => (
            <option key={z} value={z}>
              {z}
            </option>
          ))}
        </select>
        <p className={hintClass}>{t('tasks.settings.timezoneHint')}</p>
      </div>

      <div>
        <div className="flex items-center justify-between gap-3">
          <span id={`${idBase}-win`} className={labelClass}>
            {t('tasks.settings.window')}
          </span>
          <Toggle
            size="sm"
            checked={win.enabled}
            onChange={v => setWindow({ enabled: v })}
            aria-label={t('tasks.settings.window')}
          />
        </div>
        <p className={hintClass}>{t('tasks.settings.windowHint')}</p>
        {(win.enabled || windowInvalid) && (
          <div className="mt-2 flex flex-wrap items-end gap-3">
            <div>
              <label htmlFor={`${idBase}-ws`} className="block text-xs text-neutral-600 dark:text-neutral-400">
                {t('tasks.settings.windowStart')}
              </label>
              <input
                id={`${idBase}-ws`}
                type="time"
                className={inputClass}
                value={win.start}
                onChange={e => setWindow({ start: e.target.value })}
              />
            </div>
            <div>
              <label htmlFor={`${idBase}-we`} className="block text-xs text-neutral-600 dark:text-neutral-400">
                {t('tasks.settings.windowEnd')}
              </label>
              <input
                id={`${idBase}-we`}
                type="time"
                className={inputClass}
                value={win.end}
                onChange={e => setWindow({ end: e.target.value })}
              />
            </div>
          </div>
        )}
        {windowInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.windowInvalid')}
          </p>
        )}
        {affected.length > 0 && (
          <div className="mt-2 rounded-md bg-amber-50 dark:bg-amber-900/20 p-3 text-sm text-amber-800 dark:text-amber-300">
            <p>{t('tasks.window.affectedTitle')}</p>
            <ul className="mt-1 list-disc pl-5">
              {affected.map(s => (
                <li key={s.id}>
                  {getTaskLabel(s.task_key)} – {describeTiming(s.timing, fallbackZone)}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>

      <div>
        <label htmlFor={`${idBase}-disk`} className={labelClass}>
          {t('tasks.settings.minFreeDisk')}
        </label>
        <input
          id={`${idBase}-disk`}
          type="number"
          min={0}
          step={1}
          className={`${inputClass} mt-1 w-28`}
          value={Number.isNaN(disk) ? '' : disk}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.min_free_disk_gb': e.target.valueAsNumber }))}
        />
        <p className={hintClass}>{t('tasks.settings.minFreeDiskHint')}</p>
        {diskInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.minFreeDiskInvalid')}
          </p>
        )}
      </div>

      <div>
        <div className="flex items-center justify-between gap-3">
          <span className={labelClass}>{t('tasks.settings.dbOnDataVolume')}</span>
          <Toggle
            size="sm"
            checked={draft['tasks.database_on_data_volume']}
            onChange={v => setDraft(prev => ({ ...prev, 'tasks.database_on_data_volume': v }))}
            aria-label={t('tasks.settings.dbOnDataVolume')}
          />
        </div>
        <p className={hintClass}>{t('tasks.settings.dbOnDataVolumeHint')}</p>
      </div>

      <div>
        <label htmlFor={`${idBase}-limit`} className={labelClass}>
          {t('tasks.settings.geodataLimit')}
        </label>
        <input
          id={`${idBase}-limit`}
          type="number"
          min={0}
          max={720}
          step={1}
          className={`${inputClass} mt-1 w-28`}
          value={Number.isNaN(limit) ? '' : limit}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.geodata_max_runtime_hours': e.target.valueAsNumber }))}
        />
        <p className={hintClass}>{t('tasks.settings.geodataLimitHint')}</p>
        {limitInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.geodataLimitInvalid')}
          </p>
        )}
      </div>

      <div className="flex justify-end">
        <button
          type="button"
          onClick={save}
          disabled={invalid || saving}
          className="px-3 py-1.5 rounded-md text-sm font-medium bg-accent-DEFAULT text-white hover:opacity-90 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
        >
          {t('tasks.settings.save')}
        </button>
      </div>
    </div>
  )
}

export function TaskSettingsSection({
  query,
  affectedFor,
}: {
  query: ReturnType<typeof useTaskSettings>
  affectedFor: SettingsFormProps['affectedFor']
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  return (
    <SettingsSection title={t('tasks.settings.title')}>
      {query.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {query.data && (
        <TaskSettingsForm
          settings={query.data}
          affectedFor={affectedFor}
          fallbackZone={query.data['tasks.timezone']}
          onSaved={saved => queryClient.setQueryData(TASK_SETTINGS_KEY, saved)}
        />
      )}
    </SettingsSection>
  )
}

export function useTaskSettings() {
  return useQuery({ queryKey: TASK_SETTINGS_KEY, queryFn: fetchTaskSettings })
}
