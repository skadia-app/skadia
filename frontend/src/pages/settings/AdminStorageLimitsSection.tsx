import { useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { retentionValue, VersionRetentionInfo } from '@/components/VersionRetention'
import { ADMIN_SETTINGS_KEY, ADMIN_STORAGE_DASHBOARD_KEY } from '@/lib/queryKeys'
import { useToast } from '@/lib/toast'
import { getAdminSettings, putAdminSettings, type SettingField } from '@/api/adminSettings'

// ── Constants ─────────────────────────────────────────────────────────────────

const MB = 1_048_576
const GB = 1_073_741_824

// Env-var names come from the backend keys.go registration.
const ENV_VARS: Record<string, string> = {
  'limits.max_upload_bytes': 'MAX_UPLOAD_SIZE',
  'limits.max_user_storage_bytes': 'MAX_USER_STORAGE_BYTES',
  'limits.max_activity_photos_per_activity': 'MAX_ACTIVITY_PHOTOS_PER_ACTIVITY',
  'limits.max_route_photos_per_route': 'MAX_ROUTE_PHOTOS_PER_ROUTE',
}

// ── Helper ────────────────────────────────────────────────────────────────────

function fieldOf(
  settings: Record<string, Record<string, SettingField>> | undefined,
  group: string,
  key: string,
): SettingField | undefined {
  return settings?.[group]?.[key]
}

// ── Sub-component: locked hint ────────────────────────────────────────────────

// The server names the variable that locks the field (env_var); the static
// map covers servers that do not report it.
function LockedHint({ settingsKey, field }: { settingsKey: string; field: SettingField | undefined }) {
  const { t } = useTranslation()
  const envVar = field?.env_var || ENV_VARS[settingsKey] || settingsKey
  return (
    <p className="mt-1 text-xs text-amber-600 dark:text-amber-400">
      {t('settings.adminStorageLimits.lockedHint', { envVar })}
    </p>
  )
}

// ── Sub-component: field row ──────────────────────────────────────────────────

interface NumberFieldProps {
  label: string
  unit: string
  hint: string
  value: string
  placeholder?: string
  locked: boolean
  settingsKey: string
  field: SettingField | undefined
  min?: number
  onChange: (v: string) => void
}

function NumberField({
  label,
  unit,
  hint,
  value,
  placeholder,
  locked,
  settingsKey,
  field,
  min = 1,
  onChange,
}: NumberFieldProps) {
  return (
    <div className="space-y-1">
      <label className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">{label}</label>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{hint}</p>
      <div className="flex items-center gap-2 mt-1.5">
        <input
          type="number"
          min={min}
          step={1}
          value={value}
          placeholder={placeholder}
          disabled={locked}
          onChange={e => onChange(e.target.value)}
          className="w-36 rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
        />
        <span className="text-sm text-neutral-500 dark:text-neutral-400">{unit}</span>
      </div>
      {locked && <LockedHint settingsKey={settingsKey} field={field} />}
    </div>
  )
}

function draftFromField(field: SettingField | undefined, divisor = 1): string {
  if (!field || field.source === 'default') return ''
  const value = parseInt(field.value, 10)
  if (Number.isNaN(value)) return ''
  if (value === 0) return '0'
  if (value > 0) return String(Math.round(value / divisor))
  return ''
}

function placeholderFromDefault(
  field: SettingField | undefined,
  divisor = 1,
  standardLabel: string,
): string | undefined {
  if (!field) return undefined
  const value = parseInt(field.value, 10)
  if (Number.isNaN(value) || value < 0) return undefined
  return `${standardLabel}: ${Math.round(value / divisor)}`
}

function parseStrictInteger(value: string): number | null {
  if (!/^(0|[1-9]\d*)$/.test(value)) return null
  const parsed = Number(value)
  if (!Number.isSafeInteger(parsed)) return null
  return parsed
}

type RetentionDraft = { field: SettingField; value: string }

function retentionEdit(field: SettingField | undefined, draft: RetentionDraft | undefined) {
  const locked = !field || field.source === 'env' || !!field.locked || !!field.unavailable
  const current = retentionValue(field)
  // An edit only applies to the server snapshot on which it was made.
  const value = !locked && draft && draft.field === field ? draft.value : current
  const changed = value !== '' && value !== current
  const shortening = changed && (value === '0' || (value === '1' && current !== '0'))
  return { locked, current, value, changed, shortening }
}

// ── Main component ────────────────────────────────────────────────────────────

export function AdminStorageLimitsSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const {
    data: settings,
    isLoading,
    isError,
  } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
    refetchOnMount: 'always',
  })

  // Local draft state (display units)
  const [maxUploadMB, setMaxUploadMB] = useState('')
  const [maxUserStorageGB, setMaxUserStorageGB] = useState('')
  const [maxActivityPhotos, setMaxActivityPhotos] = useState('')
  const [maxRoutePhotos, setMaxRoutePhotos] = useState('')
  const [draft, setDraft] = useState<RetentionDraft>()

  // Initialise numeric limits from loaded settings.
  useEffect(() => {
    if (!settings) return
    const uploadField = fieldOf(settings, 'limits', 'max_upload_bytes')
    const storageField = fieldOf(settings, 'limits', 'max_user_storage_bytes')
    const activityPhotosField = fieldOf(settings, 'limits', 'max_activity_photos_per_activity')
    const routePhotosField = fieldOf(settings, 'limits', 'max_route_photos_per_route')

    setMaxUploadMB(draftFromField(uploadField, MB))
    setMaxUserStorageGB(draftFromField(storageField, GB))
    setMaxActivityPhotos(draftFromField(activityPhotosField))
    setMaxRoutePhotos(draftFromField(routePhotosField))
  }, [settings])

  const uploadField = fieldOf(settings, 'limits', 'max_upload_bytes')
  const storageField = fieldOf(settings, 'limits', 'max_user_storage_bytes')
  const activityPhotosField = fieldOf(settings, 'limits', 'max_activity_photos_per_activity')
  const routePhotosField = fieldOf(settings, 'limits', 'max_route_photos_per_route')
  const keepField = fieldOf(settings, 'library', 'keep_versions')

  const uploadLocked = uploadField?.locked ?? false
  const storageLocked = storageField?.locked ?? false
  const activityPhotosLocked = activityPhotosField?.locked ?? false
  const routePhotosLocked = routePhotosField?.locked ?? false
  const retention = retentionEdit(keepField, draft)

  const saveMut = useMutation({
    mutationFn: (updates: Record<string, string | null>) => putAdminSettings(updates),
    onSuccess: async () => {
      addToast({ type: 'success', title: t('settings.adminStorageLimits.saveSuccess') })
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }),
        queryClient.invalidateQueries({ queryKey: ADMIN_STORAGE_DASHBOARD_KEY }),
      ])
      setDraft(undefined)
    },
    onError: () => {
      addToast({
        type: 'error',
        title: t('settings.adminStorageLimits.saveError'),
        duration: 0,
      })
    },
  })

  function handleSave() {
    const updates: Record<string, string | null> = {}

    if (!uploadLocked) {
      const mbStr = maxUploadMB.trim()
      if (mbStr === '') {
        updates['limits.max_upload_bytes'] = null
      } else {
        const mb = parseStrictInteger(mbStr)
        if (mb === null || mb <= 0) {
          addToast({
            type: 'error',
            title: t('settings.adminStorageLimits.validationUpload.title'),
            message: t('settings.adminStorageLimits.validationUpload.message'),
            duration: 0,
          })
          return
        }
        updates['limits.max_upload_bytes'] = String(mb * MB)
      }
    }

    if (!storageLocked) {
      const gbStr = maxUserStorageGB.trim()
      if (gbStr === '') {
        updates['limits.max_user_storage_bytes'] = null
      } else {
        const gb = parseStrictInteger(gbStr)
        if (gb === null || gb < 0) {
          addToast({
            type: 'error',
            title: t('settings.adminStorageLimits.validationStorage.title'),
            message: t('settings.adminStorageLimits.validationStorage.message'),
            duration: 0,
          })
          return
        }
        updates['limits.max_user_storage_bytes'] = String(gb * GB)
      }
    }

    if (!activityPhotosLocked) {
      const countStr = maxActivityPhotos.trim()
      if (countStr === '') {
        updates['limits.max_activity_photos_per_activity'] = null
      } else {
        const count = parseStrictInteger(countStr)
        if (count === null || count < 0) {
          addToast({
            type: 'error',
            title: t('settings.adminStorageLimits.validationMediaCount.title'),
            message: t('settings.adminStorageLimits.validationMediaCount.message'),
            duration: 0,
          })
          return
        }
        updates['limits.max_activity_photos_per_activity'] = String(count)
      }
    }

    if (!routePhotosLocked) {
      const countStr = maxRoutePhotos.trim()
      if (countStr === '') {
        updates['limits.max_route_photos_per_route'] = null
      } else {
        const count = parseStrictInteger(countStr)
        if (count === null || count < 0) {
          addToast({
            type: 'error',
            title: t('settings.adminStorageLimits.validationMediaCount.title'),
            message: t('settings.adminStorageLimits.validationMediaCount.message'),
            duration: 0,
          })
          return
        }
        updates['limits.max_route_photos_per_route'] = String(count)
      }
    }

    if (retention.changed) {
      updates['library.keep_versions'] = retention.value
    }

    saveMut.mutate(updates)
  }

  const allLocked = uploadLocked && storageLocked && activityPhotosLocked && routePhotosLocked && retention.locked

  if (isLoading) {
    return (
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5">
        <p className="text-sm text-neutral-400">{t('settings.adminStorageLimits.loading')}</p>
      </div>
    )
  }

  if (isError) {
    return (
      <div className="rounded-xl border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-900/20 px-4 py-3">
        <p className="text-sm text-red-600 dark:text-red-400">{t('settings.adminStorageLimits.loadError')}</p>
      </div>
    )
  }

  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-5">
      {/* Header */}
      <div>
        <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {t('settings.adminStorageLimits.title')}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {t('settings.adminStorageLimits.description')}
        </p>
      </div>

      {/* Fields */}
      <div className="space-y-5">
        <NumberField
          label={t('settings.adminStorageLimits.maxUpload.label')}
          unit={t('settings.adminStorageLimits.maxUpload.unit')}
          hint={t('settings.adminStorageLimits.maxUpload.hint')}
          value={maxUploadMB}
          placeholder={placeholderFromDefault(uploadField, MB, t('settings.adminStorageLimits.standard'))}
          locked={uploadLocked}
          settingsKey="limits.max_upload_bytes"
          field={uploadField}
          onChange={setMaxUploadMB}
        />

        <NumberField
          label={t('settings.adminStorageLimits.maxUserStorage.label')}
          unit={t('settings.adminStorageLimits.maxUserStorage.unit')}
          hint={t('settings.adminStorageLimits.maxUserStorage.hint')}
          value={maxUserStorageGB}
          placeholder={placeholderFromDefault(storageField, GB, t('settings.adminStorageLimits.standard'))}
          locked={storageLocked}
          settingsKey="limits.max_user_storage_bytes"
          field={storageField}
          min={0}
          onChange={setMaxUserStorageGB}
        />

        <NumberField
          label={t('settings.adminStorageLimits.maxActivityPhotos.label')}
          unit={t('settings.adminStorageLimits.maxActivityPhotos.unit')}
          hint={t('settings.adminStorageLimits.maxActivityPhotos.hint')}
          value={maxActivityPhotos}
          placeholder={placeholderFromDefault(activityPhotosField, 1, t('settings.adminStorageLimits.standard'))}
          locked={activityPhotosLocked}
          settingsKey="limits.max_activity_photos_per_activity"
          field={activityPhotosField}
          min={0}
          onChange={setMaxActivityPhotos}
        />

        <NumberField
          label={t('settings.adminStorageLimits.maxRoutePhotos.label')}
          unit={t('settings.adminStorageLimits.maxRoutePhotos.unit')}
          hint={t('settings.adminStorageLimits.maxRoutePhotos.hint')}
          value={maxRoutePhotos}
          placeholder={placeholderFromDefault(routePhotosField, 1, t('settings.adminStorageLimits.standard'))}
          locked={routePhotosLocked}
          settingsKey="limits.max_route_photos_per_route"
          field={routePhotosField}
          min={0}
          onChange={setMaxRoutePhotos}
        />

        {/* Version retention */}
        <div className="space-y-1">
          <label htmlFor="keep-versions" className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t('settings.adminStorageLimits.keepVersions.label')}
          </label>
          <VersionRetentionInfo field={keepField} />
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('settings.adminStorageLimits.keepVersions.hint')}
          </p>
          <select
            id="keep-versions"
            value={retention.value}
            disabled={retention.locked || saveMut.isPending}
            onChange={e => keepField && setDraft({ field: keepField, value: e.target.value })}
            className="mt-1.5 rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {!retention.current && <option value="">{t('settings.adminStorageLimits.keepVersions.unknown')}</option>}
            <option value="0">{t('settings.adminStorageLimits.keepVersions.options.0')}</option>
            <option value="1">{t('settings.adminStorageLimits.keepVersions.options.1')}</option>
            <option value="-1">{t('settings.adminStorageLimits.keepVersions.options.-1')}</option>
          </select>
          {retention.shortening && (
            <p
              role="alert"
              className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
            >
              {t('settings.adminStorageLimits.keepVersions.warnDelete')}
            </p>
          )}
        </div>
      </div>

      {/* Save */}
      <div className="pt-1 border-t border-neutral-100 dark:border-neutral-800">
        <button
          onClick={handleSave}
          disabled={saveMut.isPending || allLocked}
          className="px-4 py-1.5 rounded-lg text-sm font-medium bg-accent-DEFAULT text-white hover:bg-accent-600 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {saveMut.isPending ? t('settings.adminStorageLimits.saving') : t('settings.adminStorageLimits.save')}
        </button>
      </div>
    </section>
  )
}
