import { useState, useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { useUser } from '@/providers/UserProvider'
import { getCapabilities } from '@/api/routes'
import { useQuery, useMutation } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { Link } from 'react-router-dom'
import { backfillEnrichment } from '@/api/enrichment'
import { ApiError } from '@/api/client'
import { fetchActiveJobs } from '@/api/jobs'
import { getJobStatusLabel, selectDisplayJobs } from '@/lib/jobLabels'
import type { EnrichmentSettings } from '@/api/types'
import { useToast } from '@/lib/toast'
import { AutoTitleDisplayPolicySelect } from '@/components/AutoTitleDisplayPolicySelect'
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { CommitSlider } from '@/components/ui/CommitSlider'
import { LoadFailed } from '@/components/gear/workshop/readState'
import { ANALYSIS_MODULES } from '@/lib/enrichmentModuleCatalog'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import {
  distanceFromDisplayValue,
  distanceInputUnit,
  distanceToDisplayValue,
  elevationFromDisplayValue,
  elevationInputUnit,
  elevationToDisplayValue,
  type UnitSystem,
} from '@/lib/units'

function roundSettingsUnitValue(value: number): number {
  return Number(value.toFixed(3))
}

function settingDistanceDisplayValue(meters: number, units: UnitSystem): number {
  return roundSettingsUnitValue(distanceToDisplayValue(meters, units))
}

function settingDistanceStoredValue(value: string, units: UnitSystem): number | null {
  const numeric = Number(value)
  if (!Number.isFinite(numeric)) return null
  return roundSettingsUnitValue(distanceFromDisplayValue(numeric, units))
}

function settingElevationDisplayValue(meters: number, units: UnitSystem): number {
  return roundSettingsUnitValue(elevationToDisplayValue(meters, units))
}

function settingElevationStoredValue(value: string, units: UnitSystem): number | null {
  const numeric = Number(value)
  if (!Number.isFinite(numeric)) return null
  return roundSettingsUnitValue(elevationFromDisplayValue(numeric, units))
}

type ThresholdUnitKind = 'fixed' | 'distance' | 'elevation'

export function AutomatischeAnalysenSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { isAdmin } = useUser()
  const unitFormatters = useUnitFormatters()

  const { settings, isError, refetch, mutation: mut } = useEnrichmentSettings()

  // One-shot legacy sync: legacy users may have enable_surface_detection=true but
  // enable_difficulty_scales=false because the scales toggle was added later. On
  // first mount, if the two fields are out of sync, bring enable_difficulty_scales
  // in line with enable_surface_detection. The useRef guard ensures this fires
  // at most once per mount, preventing any re-render loop.
  const legacySyncFiredRef = useRef(false)
  useEffect(() => {
    if (legacySyncFiredRef.current) return
    if (!settings) return
    if (settings.enable_surface_detection !== settings.enable_difficulty_scales) {
      legacySyncFiredRef.current = true
      mut.mutate({ enable_difficulty_scales: settings.enable_surface_detection })
    } else {
      legacySyncFiredRef.current = true
    }
  }, [settings]) // eslint-disable-line react-hooks/exhaustive-deps

  const { data: capabilities } = useQuery({
    queryKey: ['capabilities'],
    queryFn: getCapabilities,
    staleTime: 30_000,
  })

  // The text of the threshold being typed, until its field is left.
  const [localThresholds, setLocalThresholds] = useState<Partial<Record<string, string>>>({})
  const geoPOIAvailable = featureAvailable(capabilities, 'geo_poi_enrichment')
  const thresholdDefinitions: Array<{
    key: 'climb_min_gradient_pct' | 'climb_min_elevation_m' | 'round_trip_threshold_m'
    label: string
    unitKind: ThresholdUnitKind
    unit: string
    step: number
  }> = [
    {
      key: 'climb_min_gradient_pct',
      label: t('settingsPage.analysis.climbMinGradient'),
      unitKind: 'fixed',
      unit: '%',
      step: 0.5,
    },
    {
      key: 'climb_min_elevation_m',
      label: t('settingsPage.analysis.climbMinElevation'),
      unitKind: 'elevation',
      unit: elevationInputUnit(unitFormatters.options.units),
      step: settingElevationDisplayValue(10, unitFormatters.options.units),
    },
    {
      key: 'round_trip_threshold_m',
      label: t('settingsPage.analysis.roundTripThreshold'),
      unitKind: 'distance',
      unit: distanceInputUnit(unitFormatters.options.units),
      step: settingDistanceDisplayValue(50, unitFormatters.options.units),
    },
  ]

  function thresholdDisplayValue(unitKind: ThresholdUnitKind, metersOrPercent: number | undefined): number | string {
    if (metersOrPercent == null) return ''
    if (unitKind === 'distance') return settingDistanceDisplayValue(metersOrPercent, unitFormatters.options.units)
    if (unitKind === 'elevation') return settingElevationDisplayValue(metersOrPercent, unitFormatters.options.units)
    return metersOrPercent
  }

  function thresholdStoredValue(unitKind: ThresholdUnitKind, value: string): number | null {
    if (unitKind === 'distance') return settingDistanceStoredValue(value, unitFormatters.options.units)
    if (unitKind === 'elevation') return settingElevationStoredValue(value, unitFormatters.options.units)
    const numeric = Number(value)
    return Number.isFinite(numeric) ? numeric : null
  }

  function saveThreshold(
    key: 'climb_min_gradient_pct' | 'climb_min_elevation_m' | 'round_trip_threshold_m',
    unitKind: ThresholdUnitKind,
  ) {
    const text = localThresholds[key]
    if (text === undefined) return
    setLocalThresholds(prev => {
      const next = { ...prev }
      delete next[key]
      return next
    })
    // An emptied or unreadable field keeps the stored value instead of storing 0.
    if (!settings || text.trim() === '') return
    const value = thresholdStoredValue(unitKind, text)
    if (value != null && value !== settings[key]) mut.mutate({ [key]: value })
  }

  const jobs = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    select: selectDisplayJobs,
    enabled: isAdmin,
    refetchInterval: query =>
      query.state.data?.jobs.some(job => job.job_type === 'enrichment_backfill' && job.status === 'running')
        ? 2000
        : false,
  })
  const startBackfill = useMutation({
    mutationFn: async () => {
      try {
        const { job_id } = await backfillEnrichment()
        return { id: job_id, existing: false }
      } catch (err) {
        const id = err instanceof ApiError && err.status === 409 ? err.json?.job_id : null
        if (typeof id !== 'string' || !id) throw err
        return { id, existing: true }
      }
    },
    onSuccess: async ({ existing }) => {
      addToast({
        type: 'info',
        title: existing
          ? t('settingsPage.analysis.backfillAlreadyRunning')
          : t('settingsPage.analysis.backfillStarted'),
      })
      await jobs.refetch()
    },
    onError: () => {
      addToast({ type: 'error', title: t('settingsPage.analysis.backfillStartFailed'), duration: 0 })
    },
  })
  // Recover a running job on reload. Only show a terminal result for the
  // specific job the user started or adopted on conflict.
  const backfill =
    jobs.data?.jobs.find(job => job.job_type === 'enrichment_backfill' && job.status === 'running') ??
    jobs.data?.jobs.find(job => job.id === startBackfill.data?.id)
  const backfillRunning = startBackfill.isPending || backfill?.status === 'running'

  return (
    <SettingsSection
      title={t('settingsPage.analysis.title')}
      description={t('settingsPage.analysis.description')}
      className="space-y-6"
    >
      {isError && !settings && <LoadFailed text={t('settingsPage.analysis.loadFailed')} onRetry={refetch} />}

      <div className="space-y-2">
        {ANALYSIS_MODULES.filter(
          m => !m.parentName && (!m.requiresCapability || featureAvailable(capabilities, m.requiresCapability)),
        ).map(module => {
          const enabled = settings ? settings[module.field] !== false : true
          const mlUnavailable = module.requiresML && capabilities !== undefined && !capabilities.ml_service
          const moduleLabel = t(`settingsPage.analysis.modules.${module.name}.label`)
          const moduleDescription = t(`settingsPage.analysis.modules.${module.name}.description`)
          // Sub-modules (parentName === module.name) rendered indented below parent
          const children = ANALYSIS_MODULES.filter(
            m =>
              m.parentName === module.name &&
              (!m.requiresCapability || featureAvailable(capabilities, m.requiresCapability)),
          )
          return (
            <div key={module.field as string}>
              <div className="flex items-start justify-between gap-4 py-1">
                <div className="min-w-0 flex-1">
                  <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{moduleLabel}</span>
                  {module.requiresML && (
                    <span className="ml-2 inline-flex items-center px-1.5 py-0.5 rounded text-xs font-medium bg-violet-100 dark:bg-violet-900/40 text-violet-700 dark:text-violet-300">
                      ML
                    </span>
                  )}
                  <span className="text-xs text-neutral-500 dark:text-neutral-400 ml-2">— {moduleDescription}</span>
                  {mlUnavailable && (
                    <p className="text-xs text-amber-600 dark:text-amber-400 mt-0.5">
                      {t('settingsPage.analysis.mlUnavailable')}
                    </p>
                  )}
                </div>
                <Toggle
                  checked={enabled && !mlUnavailable}
                  onChange={() => {
                    if (!settings) return
                    const next = !(settings[module.field] ?? true)
                    // Difficulty-scales share the same OSM-snap pipeline as surface detection.
                    // Keep enable_difficulty_scales in sync so the backend gate fires correctly.
                    const patch: Partial<EnrichmentSettings> = { [module.field]: next }
                    if (module.field === 'enable_surface_detection') {
                      patch.enable_difficulty_scales = next
                    }
                    mut.mutate(patch)
                  }}
                  disabled={!settings || mut.isPending || mlUnavailable}
                  className="mt-0.5"
                  aria-label={t('settingsPage.analysis.activateModule', { module: moduleLabel })}
                />
              </div>
              {children.length > 0 && (
                <div className="ml-4 pl-4 border-l border-neutral-200 dark:border-neutral-700 space-y-1 mt-1 mb-1">
                  {children.map(child => {
                    const parentDisabled = !enabled || mlUnavailable
                    const childEnabled = settings ? settings[child.field] !== false : true
                    const childLabel = t(`settingsPage.analysis.modules.${child.name}.label`)
                    const childDescription = t(`settingsPage.analysis.modules.${child.name}.description`)
                    return (
                      <div
                        key={child.field as string}
                        className={`flex items-start justify-between gap-4 py-1 transition-opacity ${parentDisabled ? 'opacity-60' : ''}`}
                      >
                        <div className="min-w-0 flex-1">
                          <span className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                            {childLabel}
                          </span>
                          <span className="text-xs text-neutral-500 dark:text-neutral-400 ml-2">
                            — {childDescription}
                          </span>
                        </div>
                        <Toggle
                          checked={childEnabled && !parentDisabled}
                          onChange={() => {
                            if (!settings || parentDisabled) return
                            const next = !(settings[child.field] ?? true)
                            mut.mutate({ [child.field]: next })
                          }}
                          // F21: mut.isPending is a single mutation shared across all toggles.
                          // A PUT for any field locks every sub-toggle until the request settles.
                          // Per-field mutation scoping requires restructuring this section into
                          // individual useMutation hooks per field — tracked as a follow-up task.
                          disabled={!settings || mut.isPending || parentDisabled}
                          className={`mt-0.5 ${parentDisabled ? 'cursor-not-allowed' : ''}`}
                          aria-label={t('settingsPage.analysis.activateModule', { module: childLabel })}
                        />
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )
        })}
      </div>

      {settings && (
        <AutoTitleDisplayPolicySelect
          value={settings.auto_title_display_policy ?? 'source_unless_generic'}
          onChange={auto_title_display_policy => mut.mutate({ auto_title_display_policy })}
          disabled={mut.isPending || settings.enable_auto_naming === false}
        />
      )}

      {/* Summit detection radius slider */}
      {settings && geoPOIAvailable && (
        <CommitSlider
          id="summit-radius"
          min={10}
          max={150}
          step={5}
          value={settings.summit_detection_radius_m}
          valueText={unitFormatters.formatDistanceCompact}
          onCommit={summit_detection_radius_m => mut.mutateAsync({ summit_detection_radius_m })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {(input, radius) => (
            <div className="flex flex-col gap-2 py-2">
              <div className="flex items-center justify-between">
                <label htmlFor="summit-radius" className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
                  {t('settingsPage.analysis.summitRadius')}
                </label>
                <span className="tabular-nums text-sm text-neutral-600 dark:text-neutral-400">
                  {unitFormatters.formatDistanceCompact(radius)}
                </span>
              </div>
              {input}
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('settingsPage.analysis.summitRadiusDescription')}
              </p>
            </div>
          )}
        </CommitSlider>
      )}

      {/* Thresholds */}
      <div className="pt-4 border-t border-neutral-100 dark:border-neutral-800/60 space-y-4">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.analysis.thresholds')}
        </h3>
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
          {thresholdDefinitions.map(({ key, label, unitKind, unit, step }) => (
            <div key={key} className="space-y-1">
              <label htmlFor={key} className="text-xs text-neutral-500 dark:text-neutral-400">
                {label}
              </label>
              <div className="flex items-center gap-1">
                <input
                  id={key}
                  type="number"
                  step={step}
                  // Without the stored value, leaving the field must not store one.
                  disabled={!settings}
                  value={localThresholds[key] ?? thresholdDisplayValue(unitKind, settings?.[key])}
                  onChange={e => setLocalThresholds(prev => ({ ...prev, [key]: e.target.value }))}
                  onBlur={() => saveThreshold(key, unitKind)}
                  className="w-full text-sm bg-neutral-50 dark:bg-neutral-900 border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent disabled:opacity-50"
                />
                <span className="text-xs text-neutral-400 whitespace-nowrap">{unit}</span>
              </div>
            </div>
          ))}
        </div>
      </div>

      {/* Weather note */}
      <p className="text-xs text-neutral-400 dark:text-neutral-500">
        {t('settingsPage.analysis.weatherHintPrefix')}{' '}
        <Link to="/settings?tab=general" className="text-accent-DEFAULT hover:underline">
          {t('settingsPage.analysis.weatherHintLink')}
        </Link>
        .
      </p>

      {/* Backfill actions — admin only */}
      {isAdmin && (
        <div className="pt-4 border-t border-neutral-100 dark:border-neutral-800/60 space-y-3">
          <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('settingsPage.analysis.recompute')}
          </h3>
          <div className="flex flex-wrap gap-3">
            <button
              onClick={() => startBackfill.mutate()}
              disabled={backfillRunning}
              className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {backfillRunning ? t('settingsPage.analysis.running') : t('settingsPage.analysis.recomputeEnrichment')}
            </button>
          </div>
          {backfill && (
            <p role="status" className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
              {backfill.status === 'running'
                ? t('settingsPage.analysis.backfillProgress', {
                    current: backfill.progress_current,
                    total: backfill.progress_total,
                  })
                : getJobStatusLabel(backfill.status)}
            </p>
          )}
        </div>
      )}

      <p className="text-xs text-neutral-400 dark:text-neutral-500 pt-1 border-t border-neutral-100 dark:border-neutral-800/60">
        {t('settingsPage.analysis.applyNote')}
      </p>
    </SettingsSection>
  )
}
