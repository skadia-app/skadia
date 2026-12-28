import { useTranslation } from 'react-i18next'
import type { SettingField } from '@/api/adminSettings'

export function retentionValue(field: SettingField | undefined) {
  if (!field || field.invalid || field.unavailable) return ''
  return ['-1', '0', '1'].includes(field.value) ? field.value : ''
}

export function VersionRetentionInfo({ field }: { field?: SettingField }) {
  const { t } = useTranslation()
  const source =
    field?.source === 'env'
      ? t('settings.adminStorageLimits.keepVersions.env', { envVar: field.env_var || 'LIBRARY_KEEP_VERSIONS' })
      : field?.source === 'db' && !field.unavailable
        ? t('settings.adminStorageLimits.keepVersions.db')
        : field?.source === 'default'
          ? t('settings.adminStorageLimits.keepVersions.default')
          : t('settings.adminStorageLimits.keepVersions.noSource')

  return (
    <div className="space-y-1 text-xs text-neutral-600 dark:text-neutral-400">
      <p className="break-words">{source}</p>
      <p className="font-medium text-amber-800 dark:text-amber-200">
        {t('settings.adminStorageLimits.keepVersions.paused')}
      </p>
    </div>
  )
}
