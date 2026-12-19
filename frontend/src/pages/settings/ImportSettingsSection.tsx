import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useUser } from '@/providers/UserProvider'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { getImportSettings, updateImportSettings, type ImportSettings, type ConflictStrategy } from '@/api/importWizard'
import { backfillPhash } from '@/api/activityPhotos'
import { useToast } from '@/lib/toast'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

function settingsConflictStrategyOptions(t: TFunction): Array<{ value: ConflictStrategy; label: string }> {
  return [
    { value: 'enrich_missing', label: t('settingsPage.import.conflict.enrichMissingRecommended') },
    { value: 'replace_all', label: t('settingsPage.import.conflict.replaceAlways') },
    { value: 'skip', label: t('settingsPage.import.conflict.skipAlways') },
  ]
}

export function ImportSettingsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { isAdmin } = useUser()
  const unitFormatters = useUnitFormatters()
  const { data: settings } = useQuery({
    queryKey: ['import-settings'],
    queryFn: getImportSettings,
  })
  const mut = useMutation({
    mutationFn: updateImportSettings,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['import-settings'] }),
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

  const { settings: enrichSettings, mutation: enrichMut } = useEnrichmentSettings()

  const s: ImportSettings = settings ?? {
    conflict_strategy: 'enrich_missing',
    gps_duplicate_threshold: 75,
    fusion_time_window_min: 30,
  }
  const hausdorff = enrichSettings?.route_duplicate_hausdorff_m ?? 100
  const lengthDiff = enrichSettings?.route_duplicate_length_diff_km ?? 0.5
  const phashBits = enrichSettings?.phash_threshold_bits ?? 3

  // Local state for all sliders — visual feedback during drag, commit on release
  const [localGpsDup, setLocalGpsDup] = useState(s.gps_duplicate_threshold)
  const [localFusionMin, setLocalFusionMin] = useState(s.fusion_time_window_min)
  const [localHausdorff, setLocalHausdorff] = useState(hausdorff)
  const [localLengthDiff, setLocalLengthDiff] = useState(lengthDiff)
  const [localPhashBits, setLocalPhashBits] = useState(phashBits)
  const fmtDistance = unitFormatters.formatDistanceCompact

  useEffect(() => {
    setLocalGpsDup(s.gps_duplicate_threshold)
    setLocalFusionMin(s.fusion_time_window_min)
    setLocalHausdorff(hausdorff)
    setLocalLengthDiff(lengthDiff)
    setLocalPhashBits(phashBits)
  }, [s.gps_duplicate_threshold, s.fusion_time_window_min, hausdorff, lengthDiff, phashBits])

  return (
    <SettingsSection title={t('settingsPage.import.title')} className="space-y-5">
      {/* Konflikt-Strategie */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('settingsPage.import.defaultDuplicateBehavior')}
        </label>
        <select
          value={s.conflict_strategy}
          onChange={e => mut.mutate({ ...s, conflict_strategy: e.target.value as ConflictStrategy })}
          className="block w-full max-w-xs border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100"
        >
          {settingsConflictStrategyOptions(t).map(option => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.defaultDuplicateDescription')}</p>
      </div>

      {/* GPS-Duplikat-Schwellwert */}
      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.gpsDuplicateThreshold')}</span>
          <span className="tabular-nums font-mono">{localGpsDup} %</span>
        </div>
        <input
          type="range"
          min={60}
          max={95}
          step={5}
          value={localGpsDup}
          onChange={e => setLocalGpsDup(Number(e.target.value))}
          onPointerUp={() => mut.mutate({ ...s, gps_duplicate_threshold: localGpsDup })}
          onKeyUp={e => {
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
              mut.mutate({ ...s, gps_duplicate_threshold: localGpsDup })
          }}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>{t('settingsPage.import.gpsThresholdMin')}</span>
          <span>{t('settingsPage.import.gpsThresholdMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.gpsDuplicateDescription')}</p>
      </div>

      {/* Zeitfenster Fusionserkennung */}
      <div className="space-y-2">
        <div className="flex items-center justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300">
          <span>{t('settingsPage.import.fusionTimeWindow')}</span>
          <span className="tabular-nums font-mono">{localFusionMin} min</span>
        </div>
        <input
          type="range"
          min={5}
          max={120}
          step={5}
          value={localFusionMin}
          onChange={e => setLocalFusionMin(Number(e.target.value))}
          onPointerUp={() => mut.mutate({ ...s, fusion_time_window_min: localFusionMin })}
          onKeyUp={e => {
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
              mut.mutate({ ...s, fusion_time_window_min: localFusionMin })
          }}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400">
          <span>{t('settingsPage.import.fusionWindowMin')}</span>
          <span>{t('settingsPage.import.fusionWindowMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.fusionTimeDescription')}</p>
      </div>

      {/* Routen-Duplikaterkennung */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.routeDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.routeDuplicateDescription')}</p>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.maxGpsDeviation')}</span>
          <span className="tabular-nums font-mono">{fmtDistance(localHausdorff)}</span>
        </div>
        <input
          type="range"
          min={10}
          max={200}
          step={10}
          value={localHausdorff}
          onChange={e => setLocalHausdorff(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ route_duplicate_hausdorff_m: localHausdorff })}
          onBlur={() => enrichMut.mutate({ route_duplicate_hausdorff_m: localHausdorff })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>
            {fmtDistance(10)} ({t('settingsPage.import.hausdorffMinHint')})
          </span>
          <span>
            {fmtDistance(200)} ({t('settingsPage.import.hausdorffMaxHint')})
          </span>
        </div>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.maxLengthDifference')}</span>
          <span className="tabular-nums font-mono">{fmtDistance(localLengthDiff * 1000)}</span>
        </div>
        <input
          type="range"
          min={0.1}
          max={2}
          step={0.1}
          value={localLengthDiff}
          onChange={e => setLocalLengthDiff(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ route_duplicate_length_diff_km: localLengthDiff })}
          onBlur={() => enrichMut.mutate({ route_duplicate_length_diff_km: localLengthDiff })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>
            {fmtDistance(100)} ({t('settingsPage.import.lengthDiffMinHint')})
          </span>
          <span>
            {fmtDistance(2000)} ({t('settingsPage.import.lengthDiffMaxHint')})
          </span>
        </div>
      </div>

      {/* Foto-Duplikat-Erkennungsschwelle */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.photoDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.photoDuplicateDescription')}</p>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.photoDuplicateThreshold')}</span>
          <span className="tabular-nums font-mono">{localPhashBits} Bits</span>
        </div>
        <input
          type="range"
          min={1}
          max={10}
          step={1}
          value={localPhashBits}
          onChange={e => setLocalPhashBits(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ phash_threshold_bits: localPhashBits })}
          onBlur={() => enrichMut.mutate({ phash_threshold_bits: localPhashBits })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>{t('settingsPage.import.phashMin')}</span>
          <span>{t('settingsPage.import.phashMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.phashDefault')}</p>
      </div>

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
