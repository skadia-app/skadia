// "Offline-Karte" of the Daten tab: what the router serves (managed map or
// the manually placed file), the target and newest build, the cells, a move
// to another build with its progress, failed cells with "Erneut versuchen",
// "Auf neuesten Stand bringen" (confirmed with the size of a dry run), the
// manually placed file and the two settings.
import { useId, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle } from 'lucide-react'
import ConfirmModal from '@/components/ConfirmModal'
import { Spinner } from '@/components/ui/Spinner'
import { type SettingField, getAdminSettings, putAdminSettings } from '@/api/adminSettings'
import {
  GEODATA_AREAS_KEY,
  GEODATA_STORAGE_KEY,
  type GeoArea,
  type GeoOfflineStorage,
  estimateOfflineUpdate,
  requestOfflineUpdate,
  retryOfflineCells,
} from '@/api/geodata'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { useToast } from '@/lib/toast'
import {
  areaName,
  formatBuild,
  formatDate,
  formatDateTime,
  geodataApiErrorText,
  offlineCellErrorText,
  offlineUnavailableText,
} from './geodataLabels'
import { fmtBytes } from '@/lib/format'

/** Setting keys and the bounds the server accepts. */
const OFFLINE_REFRESH_DAYS_KEY = 'geodata.offline_refresh_days'
const OFFLINE_MOVE_BUDGET_KEY = 'geodata.offline_move_budget_gb'
const OFFLINE_REFRESH_DAYS_MIN = 7
const OFFLINE_REFRESH_DAYS_MAX = 365
const OFFLINE_MOVE_BUDGET_MAX = 100_000

const secondaryButtonClass =
  'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'
const primaryButtonClass =
  'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'

interface OfflineMapSectionProps {
  offline: GeoOfflineStorage
  /** Areas of the server: their names label the offline areas. */
  areas: readonly GeoArea[]
  /** Actions are blocked, e.g. until the existing geodata is taken over. */
  actionsDisabled?: boolean
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="contents">
      <dt className="text-neutral-500 dark:text-neutral-400">{label}</dt>
      <dd className="text-neutral-800 dark:text-neutral-200">{children}</dd>
    </div>
  )
}

interface SettingFieldEditorProps {
  settingKey: string
  field: SettingField | undefined
  label: string
  hint: string
  unit: string
  min: number
  max: number
  /** Value in effect (from the storage view) while no setting is read. */
  effective: number
}

/** A whole-number setting with its own save button. */
function SettingEditor({ settingKey, field, label, hint, unit, min, max, effective }: SettingFieldEditorProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const fieldId = useId()
  const [draft, setDraft] = useState<string | null>(null)
  const value = draft ?? String(effective)
  const trimmed = value.trim()
  const parsed = /^\d+$/.test(trimmed) ? Number(trimmed) : Number.NaN
  const invalid = !Number.isInteger(parsed) || parsed < min || parsed > max
  const save = useMutation({
    mutationFn: () => putAdminSettings({ [settingKey]: String(parsed) }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY })
      queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
      setDraft(null)
      addToast({ type: 'success', title: t('geodata.offline.section.settings.saved') })
    },
    onError: () => addToast({ type: 'error', title: t('geodata.offline.section.settings.saveFailed'), duration: 0 }),
  })
  return (
    <div className="space-y-1">
      <label htmlFor={fieldId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
        {label}
      </label>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{hint}</p>
      <div className="flex items-center gap-2 pt-1">
        <input
          id={fieldId}
          type="number"
          inputMode="numeric"
          min={min}
          max={max}
          step={1}
          value={value}
          disabled={field?.locked ?? false}
          aria-invalid={draft !== null && invalid}
          onChange={e => setDraft(e.target.value)}
          className="w-28 rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
        />
        <span className="text-sm text-neutral-500 dark:text-neutral-400">{unit}</span>
        <button
          type="button"
          className={primaryButtonClass}
          disabled={draft === null || invalid || save.isPending}
          onClick={() => save.mutate()}
        >
          {t('common.save')}
        </button>
      </div>
      {draft !== null && invalid && (
        <p role="alert" className="text-xs text-red-600 dark:text-red-400">
          {t('geodata.offline.section.settings.invalid', { min, max })}
        </p>
      )}
    </div>
  )
}

export default function OfflineMapSection({ offline, areas, actionsDisabled = false }: OfflineMapSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [confirm, setConfirm] = useState<{ to_build: string; cells: number; bytes: number } | null>(null)

  const { data: adminSettings } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })

  const reload = () => {
    queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
    queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
  }

  const actionFailed = (err: unknown) =>
    addToast({
      type: 'error',
      title: t('geodata.toasts.actionFailed'),
      message: geodataApiErrorText(err),
      duration: 0,
    })

  const retry = useMutation({
    mutationFn: retryOfflineCells,
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.offline.section.retryRequested') })
      reload()
    },
    onError: actionFailed,
  })

  // The dry run reads the upstream for every cell that would move; it can take about a minute.
  const estimate = useMutation({
    mutationFn: estimateOfflineUpdate,
    onSuccess: est => {
      if (est.cells === 0 && est.bytes === 0) {
        addToast({
          type: 'info',
          title: t('geodata.offline.section.alreadyCurrent', { date: formatBuild(est.to_build) }),
        })
        return
      }
      setConfirm(est)
    },
    onError: err =>
      addToast({
        type: 'error',
        title: t('geodata.offline.section.estimateFailed'),
        message: geodataApiErrorText(err),
        duration: 0,
      }),
  })

  const start = useMutation({
    mutationFn: requestOfflineUpdate,
    onSuccess: () => {
      setConfirm(null)
      addToast({ type: 'info', title: t('geodata.offline.section.updateRequested') })
      reload()
    },
    onError: err => {
      setConfirm(null)
      actionFailed(err)
    },
  })

  const { mode, cells, move, legacy } = offline
  const hasFailed = offline.errors.length > 0 || cells.failed > 0
  const areaLabel = (id: string) => {
    const area = areas.find(a => a.id === id)
    return area ? areaName(area) : id
  }
  const target = offline.target
  const settings = adminSettings?.geodata

  return (
    <div className="space-y-4">
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.offline.section.description')}</p>

      {!offline.available && (
        <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
          <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
          {t('geodata.offline.section.unavailable', { reason: offlineUnavailableText(offline.unavailable_reason) })}
        </p>
      )}

      {offline.local_store_not_shared && (
        <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
          <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
          {t('geodata.offline.section.notShared')}
        </p>
      )}

      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        <Row label={t('geodata.offline.section.mode')}>{t(`geodata.offline.section.modes.${mode}`)}</Row>
        <Row label={t('geodata.offline.section.store')}>{t(`geodata.offline.section.stores.${offline.store}`)}</Row>
        <Row label={t('geodata.offline.section.target')}>
          {target ? (
            <>
              {t('geodata.offline.section.targetValue', {
                date: formatBuild(target.build),
                schema: target.schema_version ?? '?',
              })}
              {!target.schema_compatible && (
                <span className="text-amber-700 dark:text-amber-400">
                  {' '}
                  {t('geodata.offline.section.schemaIncompatible')}
                </span>
              )}
            </>
          ) : (
            t('geodata.offline.section.targetNone')
          )}
        </Row>
        <Row label={t('geodata.offline.section.latest')}>
          {offline.latest_build ? formatBuild(offline.latest_build) : t('geodata.offline.section.latestNone')}
        </Row>
        <Row label={t('geodata.offline.section.overview')}>
          {offline.overview
            ? t('geodata.offline.section.overviewValue', {
                size: fmtBytes(offline.overview.bytes),
                date: formatBuild(offline.overview.build),
              })
            : t('geodata.offline.section.overviewMissing')}
        </Row>
        <Row label={t('geodata.offline.section.cells')}>
          <span>
            {t('geodata.offline.section.cellsValue', {
              present: cells.present,
              desired: cells.desired,
              size: fmtBytes(cells.bytes),
            })}
            {cells.working > 0 && ` · ${t('geodata.offline.section.cellsWorking', { count: cells.working })}`}
            {cells.failed > 0 && (
              <span className="text-red-700 dark:text-red-400">
                {' · '}
                {t('geodata.offline.section.cellsFailed', { count: cells.failed })}
              </span>
            )}
          </span>
          {cells.builds.length > 0 && (
            <ul className="text-xs text-neutral-500 dark:text-neutral-400">
              {cells.builds.map(b => (
                <li key={b.build}>
                  {t('geodata.offline.section.cellsPerBuild', { date: formatBuild(b.build), count: b.cells })}
                </li>
              ))}
            </ul>
          )}
        </Row>
      </dl>

      {offline.areas.length > 0 && (
        <ul className="space-y-0.5 text-xs text-neutral-600 dark:text-neutral-300">
          {offline.areas.map(a => (
            <li key={a.id}>
              {t('geodata.offline.section.areaLine', {
                label: areaLabel(a.id),
                zoom: a.max_zoom,
                count: a.cells,
                size: fmtBytes(a.cells_bytes),
              })}
            </li>
          ))}
        </ul>
      )}

      {move && (
        <div className="space-y-1" role="status">
          <p className="text-sm text-neutral-800 dark:text-neutral-200">
            {move.to_build
              ? t('geodata.offline.section.move', {
                  date: formatBuild(move.to_build),
                  done: move.done,
                  total: move.total,
                })
              : t('geodata.offline.section.moveNoTarget', { done: move.done, total: move.total })}
            {move.failed > 0 && ` ${t('geodata.offline.section.moveFailed', { count: move.failed })}`}
          </p>
          <progress
            className="h-1.5 w-full accent-accent-DEFAULT"
            value={move.done}
            max={Math.max(move.total, 1)}
            aria-label={t('geodata.offline.section.moveProgress')}
          />
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.offline.section.moveSince', { time: formatDateTime(move.since) })}
          </p>
        </div>
      )}

      {offline.schemas.length > 1 && (
        <div className="space-y-0.5">
          <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">
            {t('geodata.offline.section.schemas')}
          </p>
          <ul className="text-xs text-neutral-500 dark:text-neutral-400">
            {offline.schemas.map(s => (
              <li key={s.major}>{t('geodata.offline.section.schemaLine', { major: s.major, count: s.cells })}</li>
            ))}
          </ul>
        </div>
      )}

      {hasFailed && (
        <div className="space-y-1.5">
          <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">
            {t('geodata.offline.section.errors')}
          </p>
          <ul className="space-y-0.5 text-xs text-red-700 dark:text-red-400">
            {offline.errors.map(e => (
              <li key={e.cell}>
                {t('geodata.offline.section.errorLine', {
                  cell: e.cell === 'overview' ? t('geodata.offline.overviewName') : e.cell,
                  reason: offlineCellErrorText({ code: e.code, params: e.params }),
                })}
              </li>
            ))}
          </ul>
          <button
            type="button"
            className={secondaryButtonClass}
            disabled={actionsDisabled || retry.isPending}
            onClick={() => retry.mutate()}
          >
            {retry.isPending && <Spinner />}
            {t('geodata.offline.section.retry')}
          </button>
        </div>
      )}

      <div className="space-y-1">
        <button
          type="button"
          className={primaryButtonClass}
          disabled={
            actionsDisabled || estimate.isPending || start.isPending || cells.desired === 0 || !offline.available
          }
          onClick={() => estimate.mutate()}
        >
          {estimate.isPending && <Spinner />}
          {estimate.isPending ? t('geodata.offline.section.updating') : t('geodata.offline.section.update')}
        </button>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.offline.section.updateHint')}</p>
      </div>

      {mode === 'none' && cells.desired === 0 && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.offline.section.none')}</p>
      )}
      {legacy.present && (
        <div className="space-y-0.5 text-xs text-neutral-600 dark:text-neutral-300">
          <p className="font-medium">{t('geodata.offline.section.legacy.title')}</p>
          <p>
            {t('geodata.offline.section.legacy.file', {
              path: legacy.path ?? 'data/tiles/basemap.pmtiles',
              size: fmtBytes(legacy.bytes),
              date: formatDate(legacy.modified_at),
            })}
          </p>
          <p className="text-neutral-500 dark:text-neutral-400">
            {mode === 'managed'
              ? t('geodata.offline.section.legacy.unused')
              : t('geodata.offline.section.legacy.inUse')}
          </p>
        </div>
      )}

      <div className="space-y-3 border-t border-neutral-200 dark:border-neutral-800 pt-3">
        <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">
          {t('geodata.offline.section.settings.title')}
        </p>
        <SettingEditor
          key={`refresh-${offline.settings.refresh_days}`}
          settingKey={OFFLINE_REFRESH_DAYS_KEY}
          field={settings?.offline_refresh_days}
          label={t('geodata.offline.section.settings.refreshDays')}
          hint={t('geodata.offline.section.settings.refreshDaysHint')}
          unit={t('geodata.offline.section.settings.daysUnit')}
          min={OFFLINE_REFRESH_DAYS_MIN}
          max={OFFLINE_REFRESH_DAYS_MAX}
          effective={offline.settings.refresh_days}
        />
        <SettingEditor
          key={`budget-${offline.settings.move_budget_gb}`}
          settingKey={OFFLINE_MOVE_BUDGET_KEY}
          field={settings?.offline_move_budget_gb}
          label={t('geodata.offline.section.settings.moveBudget')}
          hint={t('geodata.offline.section.settings.moveBudgetHint')}
          unit="GB"
          min={0}
          max={OFFLINE_MOVE_BUDGET_MAX}
          effective={offline.settings.move_budget_gb}
        />
      </div>

      {confirm && (
        <ConfirmModal
          title={t('geodata.offline.section.updateConfirm.title')}
          message={[
            t('geodata.offline.section.updateConfirm.message', {
              date: formatBuild(confirm.to_build),
              count: confirm.cells,
              size: fmtBytes(confirm.bytes),
            }),
            t('geodata.offline.section.updateConfirm.note'),
          ]}
          confirmLabel={t('geodata.confirm.start')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={start.isPending}
          onConfirm={() => start.mutate()}
          onClose={() => setConfirm(null)}
        />
      )}
    </div>
  )
}
