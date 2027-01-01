import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { importConflictStrategyOptions } from '../import/importLabels'
import { useUser } from '@/providers/UserProvider'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { getImportSettings, updateImportSettings, type ImportSettings, type ConflictStrategy } from '@/api/importWizard'
import { backfillPhash } from '@/api/activityPhotos'
import { useToast } from '@/lib/toast'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { CommitSlider } from '@/components/ui/CommitSlider'
import { LoadFailed } from '@/components/gear/workshop/readState'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

const IMPORT_SETTINGS_KEY = ['import-settings'] as const

export function ImportSettingsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { isAdmin } = useUser()
  const unitFormatters = useUnitFormatters()
  const {
    data: settings,
    isError: importFailed,
    refetch: refetchImport,
  } = useQuery({
    queryKey: IMPORT_SETTINGS_KEY,
    queryFn: getImportSettings,
  })
  // A read that is still on its way holds the state before the change.
  const dropReads = () => queryClient.cancelQueries({ queryKey: IMPORT_SETTINGS_KEY })
  const mut = useMutation({
    // The API takes the whole set: changes run one after another, each on top of what the one before stored.
    scope: { id: 'import-settings' },
    mutationFn: async (patch: Partial<ImportSettings>) => {
      await dropReads()
      const stored = queryClient.getQueryData<ImportSettings>(IMPORT_SETTINGS_KEY)
      // Without the stored set a change would replace the other settings with defaults.
      if (!stored) throw new Error('import settings are not loaded')
      return updateImportSettings({ ...stored, ...patch })
    },
    onSuccess: async saved => {
      await dropReads()
      queryClient.setQueryData(IMPORT_SETTINGS_KEY, saved)
    },
    onError: () => {
      addToast({ type: 'error', title: t('settingsPage.analysis.saveFailed'), duration: 0 })
      return queryClient.invalidateQueries({ queryKey: IMPORT_SETTINGS_KEY })
    },
  })

  const [phashBackfillPending, setPhashBackfillPending] = useState(false)

  async function handlePhashBackfill() {
    setPhashBackfillPending(true)
    try {
      const result = await backfillPhash()
      if (result.status === 'already_running') {
        addToast({
          type: 'info',
          title: t('settingsPage.import.phashAlreadyRunning'),
          message: t('settingsPage.import.progressInHeader'),
        })
      } else if ((result.queued ?? 0) === 0) {
        addToast({ type: 'success', title: t('settingsPage.import.allPhotosHavePhash') })
      } else {
        addToast({
          type: 'info',
          title: t('settingsPage.import.phashBackfillStarted'),
          message: t('settingsPage.import.phashBackfillQueued', { count: result.queued }),
        })
      }
    } catch {
      addToast({ type: 'error', title: t('settingsPage.import.phashBackfillFailed'), duration: 0 })
    } finally {
      setPhashBackfillPending(false)
    }
  }

  const {
    settings: enrichSettings,
    isError: enrichFailed,
    refetch: refetchEnrich,
    mutation: enrichMut,
  } = useEnrichmentSettings()

  // Shown only while the controls are locked, until the settings are read.
  const s: ImportSettings = settings ?? {
    conflict_strategy: 'enrich_missing',
    gps_duplicate_threshold: 75,
    fusion_time_window_min: 30,
  }
  const hausdorff = enrichSettings?.route_duplicate_hausdorff_m ?? 100
  const lengthDiff = enrichSettings?.route_duplicate_length_diff_km ?? 0.5
  const phashBits = enrichSettings?.phash_threshold_bits ?? 3
  const loadFailed = (importFailed && !settings) || (enrichFailed && !enrichSettings)
  const fmtDistance = unitFormatters.formatDistanceCompact

  function reload() {
    if (!settings) void refetchImport()
    if (!enrichSettings) void refetchEnrich()
  }

  return (
    <SettingsSection title={t('settingsPage.import.title')} className="space-y-5">
      {loadFailed && <LoadFailed text={t('settingsPage.analysis.loadFailed')} onRetry={reload} />}

      {/* Konflikt-Strategie */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('settingsPage.import.defaultDuplicateBehavior')}
        </label>
        <select
          value={s.conflict_strategy}
          disabled={!settings}
          onChange={e => mut.mutate({ conflict_strategy: e.target.value as ConflictStrategy })}
          className="block w-full max-w-md border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 disabled:opacity-50"
        >
          {importConflictStrategyOptions(t, 'settings').map(option => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        {s.conflict_strategy === 'enrich_missing' && (
          <p className="mt-1 text-xs text-neutral-500">{t('importsPage.conflict.enrichMissing.desc')}</p>
        )}
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.defaultDuplicateDescription')}</p>
      </div>

      {/* GPS-Duplikat-Schwellwert */}
      <CommitSlider
        min={60}
        max={95}
        step={5}
        value={s.gps_duplicate_threshold}
        valueText={percent => `${percent} %`}
        onCommit={gps_duplicate_threshold => mut.mutateAsync({ gps_duplicate_threshold })}
        disabled={!settings}
        aria-label={t('settingsPage.import.gpsDuplicateThreshold')}
        className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {(input, shown) => (
          <div>
            <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
              <span>{t('settingsPage.import.gpsDuplicateThreshold')}</span>
              <span className="tabular-nums font-mono">{shown} %</span>
            </div>
            {input}
            <div className="flex justify-between text-xs text-neutral-400 mt-1">
              <span>{t('settingsPage.import.gpsThresholdMin')}</span>
              <span>{t('settingsPage.import.gpsThresholdMax')}</span>
            </div>
            <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.gpsDuplicateDescription')}</p>
          </div>
        )}
      </CommitSlider>

      {/* Zeitfenster Fusionserkennung */}
      <CommitSlider
        min={5}
        max={120}
        step={5}
        value={s.fusion_time_window_min}
        valueText={minutes => `${minutes} min`}
        onCommit={fusion_time_window_min => mut.mutateAsync({ fusion_time_window_min })}
        disabled={!settings}
        aria-label={t('settingsPage.import.fusionTimeWindow')}
        className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {(input, shown) => (
          <div className="space-y-2">
            <div className="flex items-center justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300">
              <span>{t('settingsPage.import.fusionTimeWindow')}</span>
              <span className="tabular-nums font-mono whitespace-nowrap ml-3">{shown} min</span>
            </div>
            {input}
            <div className="flex justify-between text-xs text-neutral-400">
              <span>{t('settingsPage.import.fusionWindowMin')}</span>
              <span>{t('settingsPage.import.fusionWindowMax')}</span>
            </div>
            <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.fusionTimeDescription')}</p>
          </div>
        )}
      </CommitSlider>

      {/* Routen-Duplikaterkennung */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.routeDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.routeDuplicateDescription')}</p>
      </div>

      <CommitSlider
        min={10}
        max={200}
        step={10}
        value={hausdorff}
        valueText={fmtDistance}
        onCommit={route_duplicate_hausdorff_m => enrichMut.mutateAsync({ route_duplicate_hausdorff_m })}
        disabled={!enrichSettings}
        aria-label={t('settingsPage.import.maxGpsDeviation')}
        className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {(input, shown) => (
          <div>
            <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
              <span>{t('settingsPage.import.maxGpsDeviation')}</span>
              <span className="tabular-nums font-mono">{fmtDistance(shown)}</span>
            </div>
            {input}
            <div className="flex justify-between text-xs text-neutral-400 mt-1">
              <span>
                {fmtDistance(10)} ({t('settingsPage.import.hausdorffMinHint')})
              </span>
              <span>
                {fmtDistance(200)} ({t('settingsPage.import.hausdorffMaxHint')})
              </span>
            </div>
          </div>
        )}
      </CommitSlider>

      <CommitSlider
        min={0.1}
        max={2}
        step={0.1}
        value={lengthDiff}
        valueText={km => fmtDistance(km * 1000)}
        onCommit={route_duplicate_length_diff_km => enrichMut.mutateAsync({ route_duplicate_length_diff_km })}
        disabled={!enrichSettings}
        aria-label={t('settingsPage.import.maxLengthDifference')}
        className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {(input, shown) => (
          <div>
            <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
              <span>{t('settingsPage.import.maxLengthDifference')}</span>
              <span className="tabular-nums font-mono">{fmtDistance(shown * 1000)}</span>
            </div>
            {input}
            <div className="flex justify-between text-xs text-neutral-400 mt-1">
              <span>
                {fmtDistance(100)} ({t('settingsPage.import.lengthDiffMinHint')})
              </span>
              <span>
                {fmtDistance(2000)} ({t('settingsPage.import.lengthDiffMaxHint')})
              </span>
            </div>
          </div>
        )}
      </CommitSlider>

      {/* Foto-Duplikat-Erkennungsschwelle */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.photoDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.photoDuplicateDescription')}</p>
      </div>

      <CommitSlider
        min={1}
        max={10}
        step={1}
        value={phashBits}
        valueText={bits => `${bits} Bits`}
        onCommit={phash_threshold_bits => enrichMut.mutateAsync({ phash_threshold_bits })}
        disabled={!enrichSettings}
        aria-label={t('settingsPage.import.photoDuplicateThreshold')}
        className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {(input, shown) => (
          <div>
            <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
              <span>{t('settingsPage.import.photoDuplicateThreshold')}</span>
              <span className="tabular-nums font-mono">{shown} Bits</span>
            </div>
            {input}
            <div className="flex justify-between text-xs text-neutral-400 mt-1">
              <span>{t('settingsPage.import.phashMin')}</span>
              <span>{t('settingsPage.import.phashMax')}</span>
            </div>
            <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.phashDefault')}</p>
          </div>
        )}
      </CommitSlider>

      {/* pHash Backfill — admin only */}
      {isAdmin && (
        <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800/60">
          <div className="flex items-center gap-3">
            <button
              onClick={handlePhashBackfill}
              disabled={phashBackfillPending}
              className="cursor-pointer whitespace-nowrap px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors min-w-[200px]"
            >
              {phashBackfillPending ? t('settingsPage.import.starting') : t('settingsPage.import.recomputePhash')}
            </button>
            <p className="text-xs text-neutral-400 dark:text-neutral-500">
              {t('settingsPage.import.phashBackfillDescription')}
            </p>
          </div>
        </div>
      )}
    </SettingsSection>
  )
}
