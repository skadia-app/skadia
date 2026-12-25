import { useState } from 'react'
import { toLocalISO } from '@/lib/dateUtils'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  listServiceEvents,
  createServiceEvent,
  deleteServiceEvent,
  listServiceIntervals,
  createServiceInterval,
  deleteServiceInterval,
} from '@/api/gear'
import type { GearStatus, GearServiceEvent, GearServiceInterval } from '@/api/types'
import { amountLabel, formatMoney } from '@/lib/currency'
import {
  formatUsageMetric,
  intervalMetrics,
  isWholeMetric,
  metricInput,
  usageMetricLabels,
  type IntervalMetric,
} from '@/lib/gearUsageMetrics'
import { displayServiceIntervalName } from '@/lib/i18nDisplay'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useUser } from '@/providers/UserProvider'
import { formatDateShort, serviceDayZone } from './formatDate'

const wholeUnits = { activity_count: 'gearPages.service.units.count', elapsed_days: 'gearPages.service.units.days' }

/** Example limits shown in the empty field. */
const typicalLimits: Record<IntervalMetric, number> = {
  distance_m: 500_000,
  elevation_gain_m: 5000,
  elevation_loss_m: 5000,
  moving_time_s: 180_000,
  activity_count: 20,
  elapsed_days: 90,
}

export default function ServiceEventsPanel({
  componentId,
  status,
  currency,
}: {
  componentId: string
  status: GearStatus
  currency?: string
}) {
  const { t, i18n } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const { timezone } = useUser()
  const isActive = status === 'active'
  const queryClient = useQueryClient()
  const [adding, setAdding] = useState(false)
  const [addingInterval, setAddingInterval] = useState(false)
  const [performedAt, setPerformedAt] = useState(toLocalISO(new Date()))
  const [description, setDescription] = useState('')
  const [cost, setCost] = useState('')
  const [notes, setNotes] = useState('')
  const [selectedIntervalId, setSelectedIntervalId] = useState('')
  const [intervalName, setIntervalName] = useState('')
  const [intervalMetric, setIntervalMetric] = useState<IntervalMetric>('moving_time_s')
  const [intervalValue, setIntervalValue] = useState('')
  const input = metricInput(intervalMetric, unitFormatters.options.units)

  const { data: events, isLoading } = useQuery({
    queryKey: ['service-events', componentId],
    queryFn: () => listServiceEvents(componentId),
  })

  const { data: intervals } = useQuery({
    queryKey: ['service-intervals', componentId],
    queryFn: () => listServiceIntervals(componentId),
  })

  function invalidateIntervals() {
    queryClient.invalidateQueries({ queryKey: ['service-intervals', componentId] })
    queryClient.invalidateQueries({ queryKey: ['maintenance-alerts'] })
  }

  function invalidateEvents() {
    queryClient.invalidateQueries({ queryKey: ['service-events', componentId] })
    invalidateIntervals()
    queryClient.invalidateQueries({ queryKey: ['gear-detail'] })
  }

  const addMut = useMutation({
    mutationFn: () =>
      createServiceEvent(componentId, {
        performed_at: new Date(performedAt).toISOString(),
        interval_id: selectedIntervalId || null,
        description: description.trim() || null,
        cost: cost ? parseFloat(cost) : null,
        notes: notes.trim() || null,
      }),
    onSuccess: () => {
      invalidateEvents()
      setAdding(false)
      setDescription('')
      setCost('')
      setNotes('')
      setSelectedIntervalId('')
    },
  })

  const deleteMut = useMutation({
    mutationFn: deleteServiceEvent,
    onSuccess: invalidateEvents,
  })

  const addIntervalMut = useMutation({
    mutationFn: () =>
      createServiceInterval(componentId, {
        name: intervalName.trim() || t(usageMetricLabels[intervalMetric]),
        metric_key: intervalMetric,
        interval_type: intervalMetric,
        interval_value: input.value(intervalValue),
        is_recurring: true,
      }),
    onSuccess: () => {
      invalidateIntervals()
      setAddingInterval(false)
      setIntervalName('')
      setIntervalValue('')
    },
  })

  const deleteIntervalMut = useMutation({
    mutationFn: deleteServiceInterval,
    onSuccess: invalidateIntervals,
  })

  return (
    <div className="mt-3 space-y-2">
      <div className="flex items-center justify-between">
        <div className="text-xs font-medium text-neutral-600 dark:text-neutral-300">
          {t('gearPages.service.history')}
        </div>
        {isActive && (
          <div className="flex items-center gap-3">
            <button
              onClick={() => setAddingInterval(!addingInterval)}
              className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
            >
              {t('gearPages.service.addInterval')}
            </button>
            <button
              onClick={() => setAdding(!adding)}
              className="text-xs text-accent-DEFAULT hover:text-accent-600 cursor-pointer"
            >
              {t('gearPages.service.addEvent')}
            </button>
          </div>
        )}
      </div>

      {intervals && intervals.length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {intervals.map((interval: GearServiceInterval) => (
            <span
              key={interval.id}
              className="inline-flex items-center gap-1 rounded bg-neutral-100 dark:bg-neutral-800 px-2 py-1 text-xs text-neutral-600 dark:text-neutral-300"
            >
              {displayServiceIntervalName(interval.name, t)}:{' '}
              {formatUsageMetric(interval.metric_key, interval.interval_value, unitFormatters)}
              <button
                onClick={() => deleteIntervalMut.mutate(interval.id)}
                disabled={deleteIntervalMut.isPending}
                className="text-neutral-400 hover:text-rose-500 disabled:opacity-50 cursor-pointer"
                title={t('gearPages.service.deleteInterval')}
              >
                x
              </button>
            </span>
          ))}
        </div>
      )}

      {isActive && addingInterval && (
        <div className="p-3 bg-neutral-50 dark:bg-neutral-800/50 rounded-lg space-y-2">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
            <label className="space-y-1">
              <span className="block text-xs text-neutral-500 dark:text-neutral-400">{t('gearPages.form.name')}</span>
              <input
                type="text"
                value={intervalName}
                onChange={e => setIntervalName(e.target.value)}
                placeholder={t('gearPages.service.intervalNamePlaceholder')}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
              />
            </label>
            <label className="space-y-1">
              <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                {t('gearPages.service.metric')}
              </span>
              <select
                value={intervalMetric}
                onChange={e => setIntervalMetric(e.target.value as IntervalMetric)}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
              >
                {intervalMetrics.map(metric => (
                  <option key={metric} value={metric}>
                    {t(usageMetricLabels[metric])}
                  </option>
                ))}
              </select>
            </label>
            <label className="space-y-1">
              <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                {t('gearPages.service.valueWithUnit', {
                  unit:
                    input.unit ?? t(wholeUnits[intervalMetric === 'elapsed_days' ? 'elapsed_days' : 'activity_count']),
                })}
              </span>
              <input
                type="number"
                value={intervalValue}
                onChange={e => setIntervalValue(e.target.value)}
                placeholder={input.text(typicalLimits[intervalMetric])}
                step={isWholeMetric(intervalMetric) ? '1' : 'any'}
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
              />
            </label>
          </div>
          <div className="flex gap-2 justify-end">
            <button
              onClick={() => setAddingInterval(false)}
              className="px-2.5 py-1 rounded text-xs text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer"
            >
              {t('gearPages.actions.cancel')}
            </button>
            <button
              onClick={() => addIntervalMut.mutate()}
              disabled={!(input.value(intervalValue) > 0) || addIntervalMut.isPending}
              className="px-2.5 py-1 rounded text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              {t('gearPages.actions.save')}
            </button>
          </div>
        </div>
      )}

      {isActive && adding && (
        <div className="p-3 bg-neutral-50 dark:bg-neutral-800/50 rounded-lg space-y-2">
          <div className="grid grid-cols-2 gap-2">
            <input
              type="date"
              value={performedAt}
              onChange={e => setPerformedAt(e.target.value)}
              className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
            />
            {intervals && intervals.length > 0 && (
              <select
                value={selectedIntervalId}
                onChange={e => setSelectedIntervalId(e.target.value)}
                className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
              >
                <option value="">{t('gearPages.service.noIntervalReset')}</option>
                {intervals.map(interval => (
                  <option key={interval.id} value={interval.id}>
                    {displayServiceIntervalName(interval.name, t)}
                  </option>
                ))}
              </select>
            )}
            <input
              type="number"
              value={cost}
              onChange={e => setCost(e.target.value)}
              placeholder={amountLabel(t('gearPages.service.costPlaceholder'), currency)}
              step="0.01"
              className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
            />
          </div>
          <input
            type="text"
            value={description}
            onChange={e => setDescription(e.target.value)}
            placeholder={t('gearPages.form.description')}
            className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
          />
          <input
            type="text"
            value={notes}
            onChange={e => setNotes(e.target.value)}
            placeholder={t('gearPages.form.notes')}
            className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
          />
          <div className="flex gap-2 justify-end">
            <button
              onClick={() => setAdding(false)}
              className="px-2.5 py-1 rounded text-xs text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer"
            >
              {t('gearPages.actions.cancel')}
            </button>
            <button
              onClick={() => addMut.mutate()}
              disabled={addMut.isPending}
              className="px-2.5 py-1 rounded text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              {t('gearPages.actions.save')}
            </button>
          </div>
        </div>
      )}

      {isLoading && <div className="text-xs text-neutral-400">{t('common.loading')}</div>}

      {events && events.length > 0 ? (
        <div className="space-y-1">
          {events.map((e: GearServiceEvent) => (
            <div key={e.id} className="flex items-center justify-between text-xs">
              <div className="flex items-center gap-2 text-neutral-600 dark:text-neutral-400">
                <span className="text-neutral-700 dark:text-neutral-300 font-medium">
                  {formatDateShort(e.performed_at, i18n.language, serviceDayZone(e.performed_at, timezone))}
                </span>
                {e.description && <span>{e.description}</span>}
                {e.cost != null && (
                  <span className="text-emerald-600 dark:text-emerald-400">
                    {formatMoney(e.cost, currency, i18n.language)}
                  </span>
                )}
              </div>
              <button
                onClick={() => deleteMut.mutate(e.id)}
                disabled={deleteMut.isPending}
                className="text-rose-500 hover:text-rose-700 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                x
              </button>
            </div>
          ))}
        </div>
      ) : (
        !isLoading && !adding && <div className="text-xs text-neutral-400">{t('gearPages.service.noEntries')}</div>
      )}
    </div>
  )
}
