import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { type HeatmapSettings, updateHeatmapSettings } from '@/api/settings'
import { useMapLayersMerged } from '@/hooks/useMapLayers'
import { type BaseMapChoice, baseMapChoices } from '@/lib/baseMapChoices'
import { mapLayerPickerText } from '@/lib/i18nDisplay'
import { loadDefaultBaseStyle, resolveBaseMapLayer, saveDefaultBaseStyle } from '@/lib/mapDefaults'
import { groupByCategory } from '@/lib/mapLayerCategory'
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { heatmapSettingsQuery } from '@/hooks/useHeatmapTiles'
import { HEATMAP_MAX_GAP_M } from '@/lib/mapHeatmap'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { isOwnBaseMapKey } from '@/lib/userMapLayer'

export function HeatmapSettingsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const unitFormatters = useUnitFormatters()
  const [localRadius, setLocalRadius] = useState<number | null>(null)
  const [defaultBaseStyle, setDefaultBaseStyle] = useState<string>(loadDefaultBaseStyle)

  // Dynamic base styles from server — replaces the old parallel hardcoded list.
  const {
    base: baseLayers,
    disabled: disabledLayers,
    raw,
    isLoaded: layersLoaded,
    userLayersLoaded,
  } = useMapLayersMerged()
  const baseMapOption = (layer: BaseMapChoice) => {
    const name = mapLayerPickerText(layer, t)
    const capability = layer.missingCapability
    return (
      <option key={layer.key} value={layer.key} disabled={capability !== undefined}>
        {capability === undefined ? name : t('settingsPage.map.missingCapability', { name, capability })}
      </option>
    )
  }
  const defaultIsAvailable = baseLayers.some(l => l.key === defaultBaseStyle)
  const defaultIsListed = defaultIsAvailable || disabledLayers.some(d => d.layer.key === defaultBaseStyle)

  // Without the stored default, every map uses the first layer (useBaseMapStyle).
  // The default stays stored: the layer may only be switched off or belong to
  // another user of this browser. A list that is still loading or failed says
  // nothing about whether the layer exists.
  const listLoaded = layersLoaded && (userLayersLoaded || !isOwnBaseMapKey(defaultBaseStyle, raw))
  const replacement = listLoaded && !defaultIsAvailable ? resolveBaseMapLayer(baseLayers, defaultBaseStyle) : null

  const heatmapSettings = useQuery(heatmapSettingsQuery)

  // Terra Incognita Radius aus Enrichment-Settings
  const { settings: enrichSettings, mutation: enrichMutation } = useEnrichmentSettings()
  const radiusMut = {
    mutate: (val: number) => {
      enrichMutation.mutate(
        { terra_incognita_radius_m: val },
        {
          onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['terra-incognita'] })
            setLocalRadius(null)
          },
        },
      )
    },
    isPending: enrichMutation.isPending,
  }
  const currentRadius = localRadius ?? enrichSettings?.terra_incognita_radius_m ?? 1000
  const radiusDirty = localRadius !== null && localRadius !== (enrichSettings?.terra_incognita_radius_m ?? 1000)
  const fmtDistance = unitFormatters.formatDistanceCompact

  return (
    <SettingsSection title={t('settingsPage.map.title')} description={t('settingsPage.map.description')}>
      {/* Default map style */}
      <div>
        <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 block mb-1">
          {t('settingsPage.map.defaultStyle')}
        </label>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mb-2">
          {t('settingsPage.map.defaultStyleDescription')}
        </p>
        <select
          value={defaultBaseStyle}
          onChange={e => {
            const val = e.target.value
            setDefaultBaseStyle(val)
            saveDefaultBaseStyle(val)
          }}
          className="w-48 px-3 py-1.5 text-sm rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100"
        >
          {!defaultIsListed && (
            <option value={defaultBaseStyle} disabled>
              {replacement
                ? t('settingsPage.map.defaultStyleReplaced', { name: mapLayerPickerText(replacement, t) })
                : t('settingsPage.map.defaultStyleNotLoaded')}
            </option>
          )}
          {groupByCategory(baseMapChoices(baseLayers, disabledLayers)).map(({ category, layers }) =>
            category === null ? (
              layers.map(baseMapOption)
            ) : (
              <optgroup key={category} label={t(`mapLayers.categories.${category}`)}>
                {layers.map(baseMapOption)}
              </optgroup>
            ),
          )}
        </select>
        {defaultIsListed && replacement && (
          <p role="status" className="mt-2 text-xs text-neutral-500 dark:text-neutral-400">
            {t('settingsPage.map.defaultStyleReplaced', { name: mapLayerPickerText(replacement, t) })}
          </p>
        )}
      </div>

      {/* ── Heatmap & Terra Incognita ── */}
      <div className="border-t border-neutral-200 dark:border-neutral-700 pt-5 space-y-5">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.map.heatmapTerra')}
        </h3>

        <div>
          <div className="flex items-center justify-between mb-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.terraRadius')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentRadius)}</span>
          </div>
          <input
            type="range"
            min={100}
            max={10000}
            step={50}
            value={currentRadius}
            onChange={e => setLocalRadius(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>
              {fmtDistance(100)} ({t('settingsPage.map.radiusMinHint')})
            </span>
            <span>
              {fmtDistance(10000)} ({t('settingsPage.map.radiusMaxHint')})
            </span>
          </div>
          <p className="text-xs text-neutral-400 mt-2">{t('settingsPage.map.radiusDescription')}</p>
          {radiusDirty && (
            <button
              onClick={() => radiusMut.mutate(currentRadius)}
              disabled={radiusMut.isPending}
              className="mt-3 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
            >
              {radiusMut.isPending ? t('settingsPage.saving') : t('settingsPage.map.saveRadius')}
            </button>
          )}
        </div>
      </div>

      {heatmapSettings.data ? (
        <TrackDisplaySettings stored={heatmapSettings.data} />
      ) : heatmapSettings.isError ? (
        <div role="alert" className="flex flex-wrap items-center gap-3 text-sm text-rose-500">
          {t('settingsPage.analysis.loadFailed')}
          <button
            type="button"
            onClick={() => void heatmapSettings.refetch()}
            className="underline underline-offset-2 cursor-pointer"
          >
            {t('common.retry')}
          </button>
        </div>
      ) : (
        <p role="status" className="text-sm text-neutral-500 dark:text-neutral-400">
          {t('common.loading')}
        </p>
      )}
    </SettingsSection>
  )
}

/**
 * The settings are saved together, so they can only be changed once the stored
 * ones are known.
 */
function TrackDisplaySettings({ stored }: { stored: HeatmapSettings }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { formatDistanceCompact: fmtDistance, options } = useUnitFormatters()
  const [localInterval, setLocalInterval] = useState<number | null>(null)
  const [localThreshold, setLocalThreshold] = useState<number | null>(null)
  const [localFilterMap, setLocalFilterMap] = useState<boolean | null>(null)
  const [localFilterActivity, setLocalFilterActivity] = useState<boolean | null>(null)

  const updateHeatmapMut = useMutation({
    mutationFn: updateHeatmapSettings,
    onSuccess: saved => {
      queryClient.setQueryData(heatmapSettingsQuery.queryKey, saved)
      setLocalInterval(null)
      setLocalThreshold(null)
      setLocalFilterMap(null)
      setLocalFilterActivity(null)
    },
  })

  const currentInterval = localInterval ?? stored.sampling_interval_m
  const currentThreshold = localThreshold ?? stored.teleport_threshold_m
  const currentFilterMap = localFilterMap ?? stored.teleport_filter_map
  const currentFilterActivity = localFilterActivity ?? stored.teleport_filter_activity

  const isDirty =
    (localInterval !== null && localInterval !== stored.sampling_interval_m) ||
    (localThreshold !== null && localThreshold !== stored.teleport_threshold_m) ||
    (localFilterMap !== null && localFilterMap !== stored.teleport_filter_map) ||
    (localFilterActivity !== null && localFilterActivity !== stored.teleport_filter_activity)

  return (
    <>
      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('settingsPage.map.samplingInterval')}
          </label>
          <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentInterval)}</span>
        </div>
        <input
          type="range"
          min={10}
          max={100}
          step={5}
          value={currentInterval}
          onChange={e => setLocalInterval(Number(e.target.value))}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>
            {fmtDistance(10)} ({t('settingsPage.map.intervalMinHint')})
          </span>
          <span>
            {fmtDistance(100)} ({t('settingsPage.map.intervalMaxHint')})
          </span>
        </div>
        <p className="text-xs text-neutral-400 mt-2">{t('settingsPage.map.intervalDescription')}</p>
      </div>

      {/* ── Teleportation gaps ── */}
      <div className="border-t border-neutral-200 dark:border-neutral-700 pt-5">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300 mb-3">
          {t('settingsPage.map.teleportGaps')}
        </h3>
        <div className="flex items-center justify-between mb-1">
          <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('settingsPage.map.hideTeleportGaps')}
          </p>
          <Toggle
            checked={!!(currentFilterMap || currentFilterActivity)}
            onChange={() => {
              const next = !(currentFilterMap || currentFilterActivity)
              setLocalFilterMap(next)
              setLocalFilterActivity(next)
            }}
            aria-label={t('settingsPage.map.hideTeleportGaps')}
          />
        </div>
        <p className="text-xs text-neutral-400 mb-4">{t('settingsPage.map.teleportDescription')}</p>

        <div className="space-y-2 mb-4">
          <label className="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              aria-describedby="heatmap-map-gap-limit"
              checked={currentFilterMap}
              onChange={e => setLocalFilterMap(e.target.checked)}
              className="h-4 w-4 rounded accent-accent-DEFAULT cursor-pointer"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('settingsPage.map.mapTracks')}</span>
          </label>
          <p id="heatmap-map-gap-limit" className="ml-6 text-xs text-neutral-500 dark:text-neutral-400">
            {t('settingsPage.map.mapGapLimit', {
              distance: fmtDistance(HEATMAP_MAX_GAP_M, options.units === 'imperial' ? 1 : 0),
            })}
          </p>
          <label className="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              checked={currentFilterActivity}
              onChange={e => setLocalFilterActivity(e.target.checked)}
              className="h-4 w-4 rounded accent-accent-DEFAULT cursor-pointer"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.activityDetailView')}
            </span>
          </label>
        </div>

        <div>
          <div className="flex items-center justify-between mb-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.minGapLength')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentThreshold)}</span>
          </div>
          <input
            type="range"
            min={100}
            max={10000}
            step={100}
            value={currentThreshold}
            onChange={e => setLocalThreshold(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>{fmtDistance(100)}</span>
            <span>{fmtDistance(10000)}</span>
          </div>
        </div>
      </div>

      {isDirty && (
        <button
          onClick={() =>
            updateHeatmapMut.mutate({
              sampling_interval_m: currentInterval,
              teleport_threshold_m: currentThreshold,
              teleport_filter_map: currentFilterMap,
              teleport_filter_activity: currentFilterActivity,
            })
          }
          disabled={updateHeatmapMut.isPending}
          className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {updateHeatmapMut.isPending ? t('settingsPage.saving') : t('settingsPage.save')}
        </button>
      )}

      {updateHeatmapMut.isError && (
        <p className="text-sm text-rose-500">
          {t('settingsPage.errorPrefix')}{' '}
          {updateHeatmapMut.error instanceof Error ? updateHeatmapMut.error.message : t('settingsPage.unknownError')}
        </p>
      )}
    </>
  )
}
