import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getChainRotation, createChainRotation, updateChainRotation, swapChain, deleteChainRotation } from '@/api/gear'
import type { GearComponent, ChainRotationMember } from '@/api/types'
import { USAGE_METRIC_LABELS, type ServiceMetricKey } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { distanceToDisplayValue, type UnitSystem } from '@/lib/units'
import {
  formatGearUsageMetricValue,
  gearMetricInputToBase,
  gearMetricBaseToInputValue,
  gearMetricInputUnit,
} from './gearMetrics'

const CHAIN_ROTATION_METRICS = [
  'distance_m',
  'moving_time_s',
  'elapsed_time_s',
  'elevation_gain_m',
  'elevation_loss_m',
] as const satisfies readonly ServiceMetricKey[]
type ChainRotationMetricKey = (typeof CHAIN_ROTATION_METRICS)[number]
const DEFAULT_INTERVAL_KM = 500

interface RotationDraft {
  name: string
  metric: ChainRotationMetricKey
  interval: string
}

function rotationPayload({ name, metric, interval }: RotationDraft, units: UnitSystem) {
  const value = gearMetricInputToBase(metric, interval, units)
  return {
    name,
    swap_interval_metric_key: metric,
    swap_interval_value: metric === 'distance_m' && !value ? DEFAULT_INTERVAL_KM * 1000 : value,
  }
}

export default function ChainRotationSection({ gearId, components }: { gearId: string; components: GearComponent[] }) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const queryClient = useQueryClient()
  const [creating, setCreating] = useState(false)

  const units = unitFormatters.options.units
  const [draft, setDraft] = useState<RotationDraft>(() => ({
    name: t('gearPages.chainRotation.defaultName'),
    metric: 'distance_m',
    interval: String(distanceToDisplayValue(DEFAULT_INTERVAL_KM * 1000, units)),
  }))
  const [sortMetric, setSortMetric] = useState<ChainRotationMetricKey>('distance_m')
  const [selectedComps, setSelectedComps] = useState<Set<string>>(new Set())
  const [edit, setEdit] = useState<RotationDraft | null>(null)
  const [editSuccess, setEditSuccess] = useState(false)

  const { data: rotation } = useQuery({
    queryKey: ['chain-rotation', gearId],
    queryFn: () => getChainRotation(gearId),
  })

  const metric = (rotation?.swap_interval_metric_key || 'distance_m') as ChainRotationMetricKey
  const intervalValue = rotation?.swap_interval_value ?? (rotation?.swap_interval_km ?? DEFAULT_INTERVAL_KM) * 1000

  const createMut = useMutation({
    mutationFn: () =>
      createChainRotation(gearId, {
        ...rotationPayload(draft, units),
        component_ids: Array.from(selectedComps),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['chain-rotation', gearId] })
      setCreating(false)
    },
  })

  const swapMut = useMutation({
    mutationFn: () => swapChain(gearId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['chain-rotation', gearId] })
      queryClient.invalidateQueries({ queryKey: ['gear-detail', gearId] })
    },
  })

  const deleteMut = useMutation({
    mutationFn: (id: string) => deleteChainRotation(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['chain-rotation', gearId] })
    },
  })

  const updateMut = useMutation({
    mutationFn: ({ id, values }: { id: string; values: RotationDraft }) =>
      updateChainRotation(id, rotationPayload({ ...values, name: values.name.trim() }, units)),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['chain-rotation', gearId] })
      setEdit(null)
      setEditSuccess(true)
      // Clear success indicator after a short delay.
      setTimeout(() => setEditSuccess(false), 2500)
    },
  })

  /** Open the edit form pre-filled with the current rotation values. */
  function openEdit() {
    if (!rotation) return

    setEdit({ name: rotation.name, metric, interval: String(gearMetricBaseToInputValue(metric, intervalValue, units)) })
    setEditSuccess(false)
  }

  function toggleComp(id: string) {
    setSelectedComps(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  // Match on both type and name so that components whose preset type was
  // stored as "drivetrain" (API bug: no separate type column) are still
  // recognised when their name contains "kette" or "chain".
  function isChainLike(c: GearComponent) {
    const haystack = `${c.type} ${c.name}`.toLowerCase()
    return haystack.includes('kette') || haystack.includes('chain')
  }

  const chainComponents = components.filter(isChainLike)
  // If the heuristic finds nothing, fall back to all active components so
  // the user is never left with an empty list.
  const selectableComponents = chainComponents.length > 0 ? chainComponents : components.filter(c => !c.is_retired)
  const usingFallback = chainComponents.length === 0 && selectableComponents.length > 0

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
      <div className="flex items-center justify-between mb-3">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('gearPages.chainRotation.title')}
        </h2>
        {!rotation && !creating && (
          <button
            onClick={() => setCreating(true)}
            className="text-sm text-accent-DEFAULT hover:text-accent-600 cursor-pointer"
          >
            {t('gearPages.chainRotation.create')}
          </button>
        )}
      </div>

      {creating && (
        <div className="space-y-3 mb-4">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <RotationFields value={draft} onChange={setDraft} units={units} />
          </div>

          <div>
            <label className="block text-xs text-neutral-500 mb-1">
              {t('gearPages.chainRotation.selectChains')}
              {usingFallback && (
                <span className="ml-1.5 text-accent-DEFAULT">{t('gearPages.chainRotation.fallbackComponents')}</span>
              )}
            </label>
            {selectableComponents.length > 0 ? (
              <div className="space-y-1">
                {selectableComponents.map(c => (
                  <label key={c.id} className="flex items-center gap-2 text-sm cursor-pointer">
                    <input
                      type="checkbox"
                      checked={selectedComps.has(c.id)}
                      onChange={() => toggleComp(c.id)}
                      className="rounded"
                    />
                    <span className="text-neutral-700 dark:text-neutral-300">{c.name}</span>
                    {c.type && <span className="text-xs text-neutral-400">({c.type})</span>}
                    <span className="text-xs text-neutral-400">
                      {unitFormatters.formatDistance(c.total_distance_m)}
                    </span>
                  </label>
                ))}
              </div>
            ) : (
              <p className="text-xs text-neutral-400">{t('gearPages.chainRotation.noComponents')}</p>
            )}
          </div>

          <div className="flex gap-2 justify-end">
            <button
              onClick={() => setCreating(false)}
              className="px-3 py-1.5 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
            >
              {t('gearPages.actions.cancel')}
            </button>
            <button
              onClick={() => createMut.mutate()}
              disabled={selectedComps.size < 2 || createMut.isPending}
              className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              {selectedComps.size < 2
                ? t('gearPages.chainRotation.createSelected', { count: selectedComps.size })
                : t('gearPages.chainRotation.createPlain')}
            </button>
          </div>
        </div>
      )}

      {rotation && (
        <div className="space-y-3">
          {/* Header row: name, swap-interval display, edit button */}
          <div className="flex items-center justify-between text-sm">
            <span className="text-neutral-700 dark:text-neutral-300 font-medium">{rotation.name}</span>
            <div className="flex items-center gap-2">
              {editSuccess && (
                <span className="text-xs text-emerald-600 dark:text-emerald-400">{t('gearPages.common.saved')}</span>
              )}
              <span className="text-xs text-neutral-500">
                {t('gearPages.chainRotation.swapEvery', {
                  value: formatGearUsageMetricValue(metric, intervalValue, unitFormatters),
                })}
              </span>
              {!edit && (
                <button
                  onClick={openEdit}
                  title={t('gearPages.actions.edit')}
                  aria-label={t('gearPages.chainRotation.editInterval')}
                  className="text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
                >
                  {/* Pencil icon */}
                  <svg
                    xmlns="http://www.w3.org/2000/svg"
                    className="w-3.5 h-3.5"
                    fill="none"
                    viewBox="0 0 24 24"
                    stroke="currentColor"
                    strokeWidth={2}
                  >
                    <path
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      d="M15.232 5.232l3.536 3.536M9 13l6.586-6.586a2 2 0 112.828 2.828L11.828 15.828A4 4 0 019 17H7v-2a4 4 0 012.172-2.828z"
                    />
                  </svg>
                </button>
              )}
            </div>
          </div>

          {/* Inline edit form for swap interval */}
          {edit && (
            <div className="p-3 bg-neutral-50 dark:bg-neutral-800/50 rounded-lg space-y-2">
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                <RotationFields value={edit} onChange={setEdit} units={units} editing />
              </div>
              <div className="flex gap-2 justify-end">
                <button
                  onClick={() => setEdit(null)}
                  className="px-2.5 py-1 rounded text-xs text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer"
                >
                  {t('gearPages.actions.cancel')}
                </button>
                <button
                  onClick={() => updateMut.mutate({ id: rotation.id, values: edit })}
                  disabled={!edit.interval || !edit.name.trim() || updateMut.isPending}
                  className="px-2.5 py-1 rounded text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
                >
                  {updateMut.isPending ? '...' : t('gearPages.actions.save')}
                </button>
              </div>
              {edit.name.trim() === '' && (
                <p className="text-xs text-rose-500">{t('gearPages.form.nameRequiredError')}</p>
              )}
              {updateMut.isError && <p className="text-xs text-rose-500">{t('gearPages.errors.saveFailed')}</p>}
            </div>
          )}

          <RotationMembers
            members={rotation.members}
            metric={metric}
            intervalValue={intervalValue}
            sortMetric={sortMetric}
            setSortMetric={setSortMetric}
          />

          <div className="flex gap-2 justify-end pt-1">
            <button
              onClick={() => deleteMut.mutate(rotation.id)}
              disabled={deleteMut.isPending}
              className="px-3 py-1.5 rounded-lg text-xs text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-900/20 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {t('gearPages.chainRotation.delete')}
            </button>
            <button
              onClick={() => swapMut.mutate()}
              disabled={swapMut.isPending}
              className="px-3 py-1.5 rounded-lg text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              {swapMut.isPending ? t('gearPages.chainRotation.swapping') : t('gearPages.chainRotation.nextChain')}
            </button>
          </div>
        </div>
      )}

      {!rotation && !creating && <p className="text-sm text-neutral-400">{t('gearPages.chainRotation.empty')}</p>}
    </div>
  )
}

function RotationFields({
  value,
  onChange,
  units,
  editing = false,
}: {
  value: RotationDraft
  onChange: (value: RotationDraft) => void
  units: UnitSystem
  editing?: boolean
}) {
  const { t } = useTranslation()
  const metricId = editing ? 'edit-chain-metric' : 'create-chain-metric'
  return (
    <>
      <div>
        <label className="block text-xs text-neutral-500 mb-1">
          {editing ? t('gearPages.chainRotation.label') : t('gearPages.form.name')}
        </label>
        <input
          type="text"
          value={value.name}
          onChange={e => onChange({ ...value, name: e.target.value })}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        />
      </div>
      <div>
        <label htmlFor={metricId} className="block text-xs text-neutral-500 mb-1">
          {t('gearPages.service.metric')}
        </label>
        <select
          id={metricId}
          value={value.metric}
          onChange={e => onChange({ ...value, metric: e.target.value as ChainRotationMetricKey })}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        >
          {CHAIN_ROTATION_METRICS.map(m => (
            <option key={m} value={m}>
              {USAGE_METRIC_LABELS[m]}
            </option>
          ))}
        </select>
      </div>
      <div>
        <label className="block text-xs text-neutral-500 mb-1">
          {t('gearPages.chainRotation.swapIntervalWithUnit', {
            unit: gearMetricInputUnit(value.metric, units, t),
          })}
        </label>
        <input
          type="number"
          value={value.interval}
          onChange={e => onChange({ ...value, interval: e.target.value })}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        />
      </div>
    </>
  )
}

/** Return the member's accumulated value for the given metric. */
function chainRotationMemberValue(member: ChainRotationMember, metric: ChainRotationMetricKey): number {
  switch (metric) {
    case 'distance_m':
      return member.total_distance_m ?? 0
    case 'moving_time_s':
      return member.total_moving_time_s ?? 0
    case 'elapsed_time_s':
      return member.total_time_s ?? 0
    case 'elevation_gain_m':
      return member.total_elevation_gain_m ?? 0
    case 'elevation_loss_m':
      return member.total_elevation_loss_m ?? 0
  }
}

function RotationMembers({
  members,
  metric,
  intervalValue,
  sortMetric,
  setSortMetric,
}: {
  members: ChainRotationMember[]
  metric: ChainRotationMetricKey
  intervalValue: number
  sortMetric: ChainRotationMetricKey
  setSortMetric: (metric: ChainRotationMetricKey) => void
}) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  if (!members?.length) return null
  const sortedMembers = [...members].sort(
    (a, b) => chainRotationMemberValue(b, sortMetric) - chainRotationMemberValue(a, sortMetric),
  )
  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between mb-1">
        <span className="text-xs text-neutral-400">{t('gearPages.chainRotation.sorting')}</span>
        <select
          value={sortMetric}
          onChange={e => setSortMetric(e.target.value as ChainRotationMetricKey)}
          className="text-xs rounded border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-1.5 py-0.5 text-neutral-700 dark:text-neutral-300"
        >
          {CHAIN_ROTATION_METRICS.map(m => (
            <option key={m} value={m}>
              {USAGE_METRIC_LABELS[m]}
            </option>
          ))}
        </select>
      </div>
      {sortedMembers.map(m => {
        const currentValue = chainRotationMemberValue(m, metric)
        const progress = intervalValue > 0 ? Math.min((currentValue / intervalValue) * 100, 100) : 0
        const isDue = progress >= 100

        return (
          <div key={m.id} className="flex items-center gap-3">
            <div
              className={`w-2 h-2 rounded-full flex-shrink-0 ${m.is_active ? 'bg-emerald-500' : 'bg-neutral-300 dark:bg-neutral-600'}`}
            />
            <div className="flex-1 min-w-0">
              <div className="flex items-center justify-between text-xs">
                <span
                  className={`font-medium ${m.is_active ? 'text-neutral-900 dark:text-neutral-100' : 'text-neutral-500 dark:text-neutral-400'}`}
                >
                  {m.component_name}
                  {m.is_active && (
                    <span className="ml-1 text-emerald-600 dark:text-emerald-400">
                      ({t('gearPages.chainRotation.installed')})
                    </span>
                  )}
                </span>
                <span className={isDue ? 'text-rose-500 font-medium' : 'text-neutral-500'}>
                  {formatGearUsageMetricValue(metric, currentValue, unitFormatters)} /{' '}
                  {formatGearUsageMetricValue(metric, intervalValue, unitFormatters)}
                </span>
              </div>
              <div className="w-full h-1 rounded-full bg-neutral-200 dark:bg-neutral-700 mt-0.5">
                <div
                  className={`h-full rounded-full transition-all ${isDue ? 'bg-rose-500' : 'bg-accent-400'}`}
                  style={{ width: `${progress}%` }}
                />
              </div>
            </div>
          </div>
        )
      })}
    </div>
  )
}
