import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getHotfolderSettings, updateHotfolderSettings, type HotfolderSettings } from '@/api/settings'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'

interface HotfolderControls {
  settings: HotfolderSettings | undefined
  isLoading: boolean
  isSaving: boolean
  setEnabled: (enabled: boolean) => void
}

export function useHotfolderSettings(enabled: boolean): HotfolderControls {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const { data: settings, isLoading } = useQuery({
    queryKey: ['hotfolder-settings'],
    queryFn: getHotfolderSettings,
    enabled,
  })

  const toggleMutation = useMutation({
    mutationFn: updateHotfolderSettings,
    onSuccess: data => queryClient.setQueryData(['hotfolder-settings'], data),
    onError: () => {
      addToast({ type: 'error', title: t('settingsPage.import.hotfolderSaveFailed'), duration: 0 })
      queryClient.invalidateQueries({ queryKey: ['hotfolder-settings'] })
    },
  })

  return {
    settings,
    isLoading,
    isSaving: toggleMutation.isPending,
    setEnabled: toggleMutation.mutate,
  }
}

export function HotfolderSettingsSection({ settings, isLoading, isSaving, setEnabled }: HotfolderControls) {
  const { t } = useTranslation()

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
      <div className="flex items-start justify-between">
        <div>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('settingsPage.import.hotfolderTitle')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
            {t('settingsPage.import.hotfolderDescription')}
          </p>
          {settings && !settings.can_edit && (
            <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">
              {t('settingsPage.import.hotfolderManaged')}
            </p>
          )}
        </div>

        <Toggle
          checked={!!settings?.hotfolder_enabled}
          onChange={setEnabled}
          disabled={!settings?.can_edit || isSaving}
          aria-label={t('settingsPage.import.hotfolderToggle')}
        />
      </div>

      {isLoading ? (
        <p className="text-sm text-neutral-400">{t('settingsPage.loading')}</p>
      ) : !settings ? (
        <p className="text-sm text-red-600 dark:text-red-400">{t('settingsPage.import.hotfolderLoadFailed')}</p>
      ) : (
        <>
          <div className="flex items-center gap-2 text-sm">
            <span className="text-neutral-500 dark:text-neutral-400">{t('settingsPage.import.pathLabel')}</span>
            <span className="font-mono text-neutral-800 dark:text-neutral-200 bg-neutral-50 dark:bg-neutral-800 px-2 py-1 rounded">
              {settings?.hotfolder_path || t('settingsPage.import.notConfigured')}
            </span>
          </div>

          <div className="flex items-center gap-2 text-sm">
            <span className="text-neutral-500 dark:text-neutral-400">{t('settingsPage.import.statusLabel')}</span>
            {settings?.hotfolder_active ? (
              <span className="inline-flex items-center gap-1.5">
                <span className="w-2 h-2 rounded-full bg-emerald-500" />
                <span className="text-emerald-600 dark:text-emerald-400">{t('settingsPage.import.active')}</span>
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5">
                <span className="w-2 h-2 rounded-full bg-neutral-400" />
                <span className="text-neutral-500 dark:text-neutral-400">{t('settingsPage.import.inactive')}</span>
              </span>
            )}
          </div>
        </>
      )}
    </section>
  )
}
