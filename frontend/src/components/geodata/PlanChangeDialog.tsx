// "Änderung planen …": a change of an area on a later day, for example the
// end of a trip. Either a change of its features, automatic updates and the
// detail level of its offline map
// (stored as a delta against the area as it is on that day) or its removal.
// Removing the area or its map data asks first, with the same texts as the
// immediate action; the server runs the change at 00:00 of the day in the
// zone of the tasks.
import { useId, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import ConfirmModal from '@/components/ConfirmModal'
import { useToast } from '@/lib/toast'
import {
  GEODATA_AREAS_KEY,
  GEO_OFFLINE_DETAIL_DEFAULT,
  type GeoArea,
  type GeoBRouterMode,
  type GeoFeature,
  type PlanGeoAreaChangeRequest,
  planGeoAreaChange,
  sortFeatures,
  withRequirements,
} from '@/api/geodata'
import { FeatureList, OfflineDetailSelect } from './AreaDialog'
import {
  areaDeleteMessage,
  areaName,
  earliestPlanDay,
  formatDay,
  geodataApiErrorText,
  plannedChangeText,
} from './geodataLabels'

/** Query key of the task schedules: a planned change is one of them. */
const TASK_SCHEDULES_KEY = ['admin-task-schedules'] as const

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'

type ChangeKind = 'features' | 'delete'

export interface PlanChangeDialogProps {
  area: GeoArea
  /** Every area: names the area that keeps a shared map file in the removal confirmation. */
  areas: readonly GeoArea[]
  /** Features this server offers, in canonical order. */
  offered: readonly GeoFeature[]
  brouterMode?: GeoBRouterMode
  /**
   * Zone of the tasks (`tasks.timezone`); the day starts there. Required: the
   * browser's zone could name a day that has begun for the server already.
   */
  timeZone: string
  now?: Date
  onClose: () => void
}

/** Request of the dialog's choice; null when it changes nothing. */
export function plannedChangeRequest(
  area: GeoArea,
  date: string,
  kind: ChangeKind,
  features: readonly GeoFeature[],
  autoUpdate: boolean,
  offlineDetail: number = GEO_OFFLINE_DETAIL_DEFAULT,
): PlanGeoAreaChangeRequest | null {
  if (kind === 'delete') return { date, delete: true }
  const add = sortFeatures(features.filter(f => !area.features.includes(f)))
  const remove = sortFeatures(area.features.filter(f => !features.includes(f)))
  // Automatic updates only refresh map data.
  const auto = features.includes('osm_data') && autoUpdate !== area.auto_update ? autoUpdate : undefined
  // The detail level goes with the feature when it is added, else only when it changes.
  const detail =
    features.includes('offline_map') &&
    (!area.features.includes('offline_map') || offlineDetail !== (area.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT))
      ? offlineDetail
      : undefined
  if (add.length === 0 && remove.length === 0 && auto === undefined && detail === undefined) return null
  return {
    date,
    ...(add.length > 0 ? { add_features: add } : {}),
    ...(remove.length > 0 ? { remove_features: remove } : {}),
    ...(auto !== undefined ? { auto_update: auto } : {}),
    ...(detail !== undefined ? { offline_detail: detail } : {}),
  }
}

export default function PlanChangeDialog({
  area,
  areas,
  offered,
  brouterMode,
  timeZone,
  now,
  onClose,
}: PlanChangeDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const dateId = useId()
  const dateHintId = useId()
  const autoId = useId()

  const earliest = earliestPlanDay(now ?? new Date(), timeZone)
  const [date, setDate] = useState(earliest)
  const [kind, setKind] = useState<ChangeKind>('features')
  const [features, setFeatures] = useState<GeoFeature[]>(() => sortFeatures(area.features))
  const [autoUpdate, setAutoUpdate] = useState(area.auto_update)
  const [offlineDetail, setOfflineDetail] = useState<number>(area.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT)
  const [confirming, setConfirming] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const dateValid = /^\d{4}-\d{2}-\d{2}$/.test(date) && date >= earliest
  const request = dateValid ? plannedChangeRequest(area, date, kind, features, autoUpdate, offlineDetail) : null
  const removesOSM = kind === 'features' && area.features.includes('osm_data') && !features.includes('osm_data')
  const needsConfirm = kind === 'delete' || removesOSM
  const day = dateValid ? formatDay(date) : ''
  const label = areaName(area)

  const save = useMutation({
    mutationFn: (req: PlanGeoAreaChangeRequest) => planGeoAreaChange(area.id, req),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
      queryClient.invalidateQueries({ queryKey: TASK_SCHEDULES_KEY })
      addToast({ type: 'success', title: t('geodata.planned.saved', { date: day }) })
      onClose()
    },
    onError: err => {
      setConfirming(false)
      setError(geodataApiErrorText(err))
    },
  })

  function submit() {
    setError(null)
    if (!request) return
    if (needsConfirm && !confirming) {
      setConfirming(true)
      return
    }
    save.mutate(request)
  }

  const listed = sortFeatures([...offered, ...area.features])
  const hasOSM = features.includes('osm_data')

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-lg" ariaLabelledBy={titleId} className="w-[95vw]">
      <div className="flex max-h-[85vh] flex-col gap-4">
        <div className="flex items-start justify-between gap-3">
          <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('geodata.planned.dialogTitle', { label })}
          </h2>
          <button
            type="button"
            onClick={onClose}
            aria-label={t('common.close')}
            className="rounded p-1 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
          >
            <X size={16} aria-hidden="true" />
          </button>
        </div>

        <div className="space-y-5 overflow-y-auto pr-1">
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.planned.intro')}</p>

          <div className="space-y-1">
            <label htmlFor={dateId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
              {t('geodata.planned.date')}
            </label>
            <input
              id={dateId}
              type="date"
              min={earliest}
              value={date}
              required
              aria-invalid={!dateValid}
              aria-describedby={dateHintId}
              onChange={e => setDate(e.target.value)}
              className={inputClass}
            />
            <p id={dateHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('geodata.planned.dateHintZone', { zone: timeZone })}
            </p>
            {!dateValid && (
              <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                {t('geodata.planned.dateInvalid', { date: formatDay(earliest) })}
              </p>
            )}
          </div>

          <fieldset className="space-y-2">
            <legend className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">
              {t('geodata.planned.kind')}
            </legend>
            {(['features', 'delete'] as const).map(k => (
              <label key={k} className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
                <input
                  type="radio"
                  name={`${titleId}-kind`}
                  className="accent-accent-DEFAULT"
                  checked={kind === k}
                  onChange={() => setKind(k)}
                />
                {k === 'features' ? t('geodata.actions.editFeatures') : t('geodata.planned.kindDelete')}
              </label>
            ))}
          </fieldset>

          {kind === 'features' && (
            <div className="space-y-3">
              <FeatureList
                listed={listed}
                selected={features}
                offered={offered}
                brouterMode={brouterMode}
                onToggle={(f, checked) =>
                  setFeatures(prev =>
                    checked ? withRequirements([...prev, f], brouterMode) : prev.filter(x => x !== f),
                  )
                }
              />
              {features.includes('offline_map') && (
                <OfflineDetailSelect value={offlineDetail} onChange={setOfflineDetail} />
              )}
              {removesOSM && (
                <p role="alert" className="text-xs text-red-700 dark:text-red-400">
                  {t('geodata.dialog.removesMapData')}
                </p>
              )}
              {hasOSM ? (
                <div className="flex items-center gap-2 text-sm text-neutral-800 dark:text-neutral-200">
                  <input
                    id={autoId}
                    type="checkbox"
                    className="accent-accent-DEFAULT"
                    checked={autoUpdate}
                    onChange={e => setAutoUpdate(e.target.checked)}
                  />
                  <label htmlFor={autoId}>{t('geodata.dialog.autoUpdate')}</label>
                </div>
              ) : (
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {t('geodata.dialog.autoUpdateNeedsMapData')}
                </p>
              )}
              {features.length === 0 && (
                <p className="text-xs text-amber-700 dark:text-amber-400">{t('geodata.planned.noFeatureLeft')}</p>
              )}
            </div>
          )}

          <p className="rounded-lg bg-neutral-50 dark:bg-neutral-800/40 p-3 text-sm text-neutral-700 dark:text-neutral-300">
            {request
              ? t('geodata.planned.summary', { date: day, change: plannedChangeText(request) })
              : t('geodata.planned.nothing')}
          </p>

          {error && (
            <p role="alert" className="text-sm text-red-700 dark:text-red-400">
              {error}
            </p>
          )}
        </div>

        <div className="flex justify-end gap-2 border-t border-neutral-200 dark:border-neutral-800 pt-3">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            onClick={submit}
            disabled={!request || (kind === 'features' && features.length === 0) || save.isPending}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {needsConfirm ? t('geodata.planned.submitConfirm') : t('geodata.planned.submit')}
          </button>
        </div>
      </div>

      {confirming && request && (
        <ConfirmModal
          title={
            kind === 'delete'
              ? t('geodata.planned.deleteConfirm.title', { label, date: day })
              : t('geodata.planned.removeOSMConfirm.title', { label, date: day })
          }
          message={
            kind === 'delete'
              ? [...areaDeleteMessage(area, areas), t('geodata.planned.todayState')]
              : t('geodata.removeOSM.message')
          }
          confirmLabel={
            kind === 'delete'
              ? t('geodata.planned.deleteConfirm.confirm', { date: day })
              : t('geodata.planned.removeOSMConfirm.confirm', { date: day })
          }
          isPending={save.isPending}
          onConfirm={() => save.mutate(request)}
          onClose={() => setConfirming(false)}
        />
      )}
    </ModalShell>
  )
}
