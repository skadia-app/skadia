// Server settings for derived data in "Server-Standard": when outdated
// derived cells are rebuilt (geodata.derived_rebuild) and whether routing
// segments are downloaded or built here (geodata.brouter_mode). Only the
// values the server offers are selectable, and a value the server does not
// offer together with the other setting's choice is disabled with a hint.
// Building segments here needs map data in every area with BRouter routing:
// the switch names the areas without it and is not sent while there are any.
import { useId, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, Info } from 'lucide-react'
import {
  GEODATA_DEFAULTS_KEY,
  type GeoArea,
  type GeoBRouterMode,
  type GeoDefaults,
  type GeoDefaultsUpdate,
  type GeoDerivedRebuild,
  geodataApiErrorCode,
  policyCombinationExcluded,
  putGeodataDefaults,
} from '@/api/geodata'
import { ApiError } from '@/api/client'
import { useToast } from '@/lib/toast'
import { areaName, geodataApiErrorText } from './geodataLabels'

const selectClass =
  'rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT'
const primaryButtonClass =
  'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

/** Areas that building segments here would leave without segments: BRouter routing without map data. */
function areasWithoutMapData(areas: readonly GeoArea[]): GeoArea[] {
  return areas.filter(
    a =>
      a.features.includes('routing_brouter') && !a.features.includes('osm_data') && !a.requested_ops.includes('delete'),
  )
}

/** Names as a list in the UI language. */
function nameList(names: string[], language: string): string {
  return new Intl.ListFormat(language || 'de', { style: 'long', type: 'conjunction' }).format(names)
}

/** Offered values, plus the stored one when the server no longer offers it (shown, marked). */
function choices<T extends string>(offered: readonly T[] | undefined, current: T | undefined): T[] {
  const list = [...(offered ?? [])]
  if (current && !list.includes(current)) list.push(current)
  return list
}

export default function DerivedSettingsEditor({
  defaults,
  areas,
}: {
  defaults: GeoDefaults | undefined
  /** The areas, to name those without map data before segments are built here; absent while unknown. */
  areas?: readonly GeoArea[]
}) {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const rebuildId = useId()
  const modeId = useId()
  const [draft, setDraft] = useState<GeoDefaultsUpdate>({})

  // The server names the areas without map data (details.areas: [{id, label}]).
  const saveErrorText = (err: unknown) => {
    if (geodataApiErrorCode(err) !== 'build_needs_map_data' || !(err instanceof ApiError)) {
      return geodataApiErrorText(err)
    }
    const details = err.json?.details as { areas?: { id?: unknown; label?: unknown }[] } | undefined
    const names = (details?.areas ?? []).map(ref => {
      const known = areas?.find(a => a.id === ref.id)
      if (known) return areaName(known)
      return typeof ref.label === 'string' ? ref.label : String(ref.id ?? '')
    })
    return t('geodata.apiErrors.build_needs_map_data', { areas: nameList(names, i18n.language) })
  }

  const save = useMutation({
    mutationFn: putGeodataDefaults,
    onSuccess: saved => {
      queryClient.setQueryData(GEODATA_DEFAULTS_KEY, saved)
      setDraft({})
      addToast({ type: 'success', title: t('geodata.derivedSettings.saved') })
    },
    onError: err =>
      addToast({
        type: 'error',
        title: t('geodata.derivedSettings.saveFailed'),
        message: saveErrorText(err),
        duration: 0,
      }),
  })

  const offered = defaults?.offered
  const rebuildOffered = offered?.derived_rebuild ?? []
  const modeOffered = offered?.brouter_mode ?? []
  if (!defaults || (rebuildOffered.length === 0 && modeOffered.length === 0)) return null

  const rebuild = draft.derived_rebuild ?? defaults.derived_rebuild
  const mode = draft.brouter_mode ?? defaults.brouter_mode
  const changes: GeoDefaultsUpdate = {}
  if (rebuild !== undefined && rebuild !== defaults.derived_rebuild) changes.derived_rebuild = rebuild
  if (mode !== undefined && mode !== defaults.brouter_mode) changes.brouter_mode = mode
  const withoutMapData = changes.brouter_mode === 'build' ? areasWithoutMapData(areas ?? []) : []
  const changed = Object.keys(changes).length > 0
  const offeredLabel = (label: string, isOffered: boolean) =>
    isOffered ? label : t('geodata.derivedSettings.notOffered', { label })
  // Options not offered together with the other setting's current choice.
  const rebuildExcluded = (v: GeoDerivedRebuild) => policyCombinationExcluded(defaults, v, mode)
  const modeExcluded = (v: GeoBRouterMode) => policyCombinationExcluded(defaults, rebuild, v)
  const rebuildChoices = choices(rebuildOffered, defaults.derived_rebuild)
  const modeChoices = choices(modeOffered, defaults.brouter_mode)
  const hint = (
    <p className="flex items-start gap-1.5 text-xs text-neutral-500 dark:text-neutral-400">
      <Info size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
      {t('geodata.derivedSettings.combinationHint')}
    </p>
  )

  return (
    <div className="space-y-3 border-t border-neutral-200 dark:border-neutral-800 pt-3">
      {rebuildOffered.length > 0 && (
        <div className="space-y-1">
          <label htmlFor={rebuildId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t('geodata.derivedSettings.rebuildLabel')}
          </label>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.derivedSettings.rebuildHint')}</p>
          <select
            id={rebuildId}
            className={selectClass}
            value={rebuild ?? ''}
            onChange={e => setDraft({ ...draft, derived_rebuild: e.target.value as GeoDerivedRebuild })}
          >
            {rebuild === undefined && <option value="" disabled />}
            {rebuildChoices.map(v => (
              <option key={v} value={v} disabled={!rebuildOffered.includes(v) || rebuildExcluded(v)}>
                {offeredLabel(t(`geodata.derivedSettings.rebuild.${v}`), rebuildOffered.includes(v))}
              </option>
            ))}
          </select>
          {rebuildChoices.some(rebuildExcluded) && hint}
        </div>
      )}
      {modeOffered.length > 0 && (
        <div className="space-y-1">
          <label htmlFor={modeId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t('geodata.derivedSettings.modeLabel')}
          </label>
          <select
            id={modeId}
            className={selectClass}
            value={mode ?? ''}
            onChange={e => setDraft({ ...draft, brouter_mode: e.target.value as GeoBRouterMode })}
          >
            {mode === undefined && <option value="" disabled />}
            {modeChoices.map(v => (
              <option key={v} value={v} disabled={!modeOffered.includes(v) || modeExcluded(v)}>
                {offeredLabel(t(`geodata.derivedSettings.mode.${v}`), modeOffered.includes(v))}
              </option>
            ))}
          </select>
          {modeChoices.some(modeExcluded) && hint}
          {mode === 'build' && defaults.segment_build?.available === false && (
            <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
              <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
              {t('geodata.derivedSettings.buildUnavailable')}
            </p>
          )}
          {changes.brouter_mode === 'build' && (
            <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
              <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
              {t('geodata.derivedSettings.buildWarning')}
            </p>
          )}
          {withoutMapData.length > 0 && (
            <p role="alert" className="flex items-start gap-1.5 text-xs text-red-700 dark:text-red-400">
              <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
              {t('geodata.derivedSettings.buildNeedsMapData', {
                count: withoutMapData.length,
                areas: nameList(
                  withoutMapData.map(a => areaName(a)),
                  i18n.language,
                ),
              })}
            </p>
          )}
        </div>
      )}
      <button
        type="button"
        className={primaryButtonClass}
        disabled={!changed || save.isPending || withoutMapData.length > 0}
        onClick={() => save.mutate(changes)}
      >
        {t('common.save')}
      </button>
    </div>
  )
}
