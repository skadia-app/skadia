import { useState } from 'react'
import { useInfiniteQuery, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useParams, useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { Pencil, Check, X, Trash2, Merge } from 'lucide-react'
import {
  fetchDevice,
  fetchDevices,
  fetchDeviceActivities,
  updateDeviceCustomName,
  deleteDevice,
  mergeDevices,
} from '@/api/hardware'
import type { DeviceActivity } from '@/api/hardware'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useModal } from '@/lib/modal'
import { sportLabel } from '@/lib/sportTaxonomy'
import { connectionTypeLabel, deviceTypeBadgeLabel, hardwareDeviceName, hardwareDeviceOption } from '@/lib/deviceUtils'
import { fmtDateMedium } from '@/lib/format'
import { DeviceValueRulesSection } from '@/components/device/DeviceValueRulesSection'
import { LoadFailed } from '@/components/gear/workshop/readState'

// The server sends at least this many activities unless they are the last ones.
const ACTIVITIES_PAGE_SIZE = 50

function ActivityRow({ activity }: { activity: DeviceActivity }) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const date = fmtDateMedium(activity.started_at, activity.timezone)

  return (
    <Link
      to={`/activities/${activity.id}`}
      className="flex items-center justify-between px-4 py-3 rounded-lg border border-neutral-200 dark:border-neutral-800
                 hover:border-accent-400 dark:hover:border-accent-600 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-all"
    >
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">
          {activity.title || t('devicePages.untitledActivity')}
        </div>
        <div className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {sportLabel(activity.sport_type)} · {date}
        </div>
      </div>
      {activity.distance_m > 0 && (
        <div className="ml-3 text-sm font-medium text-neutral-700 dark:text-neutral-300 tabular-nums flex-shrink-0">
          {formatDistance(activity.distance_m)}
        </div>
      )}
    </Link>
  )
}

function useDeviceActivities(id: string | undefined) {
  return useInfiniteQuery({
    queryKey: ['device-activities', id],
    queryFn: ({ pageParam }) => fetchDeviceActivities(id!, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: lastPage =>
      lastPage.length >= ACTIVITIES_PAGE_SIZE ? lastPage[lastPage.length - 1].started_at : undefined,
    enabled: !!id,
  })
}

function ActivityList({ query, count }: { query: ReturnType<typeof useDeviceActivities>; count: number }) {
  const { t } = useTranslation()
  const { isPending, isError, isFetching, isFetchNextPageError, hasNextPage, fetchNextPage, refetch } = query
  // A page can repeat an activity whose start changed after an earlier page was loaded.
  const activities = [...new Map(query.data?.pages.flat().map(activity => [activity.id, activity])).values()]

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('devicePages.activities')}
          {count > 0 && (
            <span className="ml-2 text-sm font-normal text-neutral-500 dark:text-neutral-400">({count})</span>
          )}
        </h2>
      </div>

      {isPending ? (
        <div className="text-center py-8 text-neutral-400">{t('devicePages.loadingActivities')}</div>
      ) : (
        <>
          <div className="space-y-2">
            {activities.map(activity => (
              <ActivityRow key={activity.id} activity={activity} />
            ))}
          </div>
          {isError && !isFetching ? (
            <LoadFailed
              onRetry={isFetchNextPageError ? fetchNextPage : refetch}
              text={t('devicePages.activitiesLoadFailed')}
              className="justify-center py-2"
            />
          ) : activities.length === 0 ? (
            <div className="text-center py-8 text-neutral-400">{t('devicePages.noActivitiesForDevice')}</div>
          ) : (
            hasNextPage && (
              <div className="pt-2 text-center">
                <button
                  onClick={() => void fetchNextPage()}
                  disabled={isFetching}
                  className="px-4 py-2 rounded-lg text-sm font-medium border border-neutral-200 dark:border-neutral-800 text-neutral-600 dark:text-neutral-400
                           hover:border-accent-400 dark:hover:border-accent-600 hover:text-neutral-900 dark:hover:text-neutral-100 transition-all cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  {isFetching ? t('devicePages.loading') : t('devicePages.loadMore')}
                </button>
              </div>
            )
          )}
        </>
      )}
    </div>
  )
}

export default function DeviceDetailPage() {
  const { t, i18n } = useTranslation()
  const { id } = useParams<{ id: string }>()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [editingName, setEditingName] = useState(false)
  const [nameInput, setNameInput] = useState('')
  const [showMerge, setShowMerge] = useState(false)
  const [mergeTargetId, setMergeTargetId] = useState('')
  const { openModal } = useModal()

  const { data: device, isLoading: deviceLoading } = useQuery({
    queryKey: ['device', id],
    queryFn: () => fetchDevice(id!),
    enabled: !!id,
  })
  const activities = useDeviceActivities(id)

  const renameMutation = useMutation({
    mutationFn: (name: string) => updateDeviceCustomName(id!, name),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['device', id] })
      queryClient.invalidateQueries({ queryKey: ['devices'] })
      setEditingName(false)
    },
  })

  const deleteMutation = useMutation({
    mutationFn: () => deleteDevice(id!),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['devices'] })
      navigate(`/hardware/${device?.type ?? 'recorder'}`)
    },
  })

  const mergeMutation = useMutation({
    mutationFn: (targetId: string) => mergeDevices(id!, targetId),
    onSuccess: (_, targetId) => {
      queryClient.invalidateQueries({ queryKey: ['devices'] })
      // The target has taken over this device's activities.
      queryClient.invalidateQueries({ queryKey: ['device', targetId] })
      queryClient.invalidateQueries({ queryKey: ['device-activities', targetId] })
      navigate(`/hardware/${device?.type ?? 'recorder'}`)
    },
  })

  // Other devices of the same type for merge selection.
  const { data: mergeTargets } = useQuery({
    queryKey: ['devices', device?.type],
    queryFn: () => fetchDevices(device?.type),
    enabled: showMerge && !!device?.type,
  })

  if (deviceLoading) {
    return (
      <div className="flex items-center justify-center h-64 text-neutral-400">{t('devicePages.loadingDevice')}</div>
    )
  }

  if (!device) {
    return <div className="text-center py-16 text-neutral-400">{t('devicePages.deviceNotFound')}</div>
  }

  const displayName = hardwareDeviceName(device, t('devicePages.unknown'))
  const backType = device.type ?? 'recorder'
  const backLabel = backType === 'recorder' ? t('devicePages.recorders') : t('devicePages.sensors')

  const firstSeen = device.first_seen_at ? fmtDateMedium(device.first_seen_at, undefined, i18n.language) : null
  const lastSeen = device.last_seen_at ? fmtDateMedium(device.last_seen_at, undefined, i18n.language) : null

  const connType = connectionTypeLabel(device.source_type)
  const connBadgeStyle =
    device.source_type === 'antplus'
      ? 'bg-amber-50 text-amber-700 dark:bg-amber-900/20 dark:text-amber-400'
      : 'bg-blue-50 text-blue-700 dark:bg-blue-900/20 dark:text-blue-400'

  return (
    <div className="space-y-6">
      {/* Header with back link */}
      <div className="flex items-center gap-3">
        <Link
          to={`/hardware/${backType}`}
          className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 transition-colors"
        >
          ← {backLabel}
        </Link>
      </div>

      {/* Device name + inline edit */}
      <div className="flex items-center gap-3">
        {editingName ? (
          <div className="flex items-center gap-2 flex-1">
            <input
              type="text"
              value={nameInput}
              onChange={e => setNameInput(e.target.value)}
              onKeyDown={e => {
                if (e.key === 'Enter') renameMutation.mutate(nameInput)
                if (e.key === 'Escape') setEditingName(false)
              }}
              className="text-2xl font-semibold bg-transparent border-b-2 border-accent-DEFAULT outline-none text-neutral-900 dark:text-neutral-100 flex-1"
              autoFocus
            />
            <button
              onClick={() => renameMutation.mutate(nameInput)}
              disabled={renameMutation.isPending}
              className="p-1.5 rounded-lg text-emerald-600 hover:bg-emerald-50 dark:hover:bg-emerald-900/20 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              title={t('devicePages.save')}
            >
              <Check className="w-5 h-5" />
            </button>
            <button
              onClick={() => setEditingName(false)}
              className="p-1.5 rounded-lg text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              title={t('common.cancel')}
            >
              <X className="w-5 h-5" />
            </button>
          </div>
        ) : (
          <div className="flex items-center gap-2">
            <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{displayName}</h1>
            <button
              onClick={() => {
                setNameInput(device.custom_name ?? '')
                setEditingName(true)
              }}
              className="p-1.5 rounded-lg text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              title={t('devicePages.editName')}
            >
              <Pencil className="w-4 h-4" />
            </button>
          </div>
        )}
      </div>

      {/* Info grid */}
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5">
        <h2 className="text-sm font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wider mb-4">
          {t('devicePages.infoTitle')}
        </h2>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-4">
          {device.manufacturer && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.manufacturer')}</div>
              <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 mt-0.5">
                {device.manufacturer}
              </div>
            </div>
          )}
          {device.product_name && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.product')}</div>
              <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 mt-0.5">
                {device.product_name}
              </div>
            </div>
          )}
          {device.serial_number != null && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.serialNumber')}</div>
              <div className="text-sm font-medium font-mono text-neutral-900 dark:text-neutral-100 mt-0.5">
                {device.serial_number}
              </div>
            </div>
          )}
          {connType && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.connection')}</div>
              <div className="mt-0.5">
                <span className={`text-xs px-2 py-0.5 rounded-full font-medium ${connBadgeStyle}`}>{connType}</span>
              </div>
            </div>
          )}
          {firstSeen && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.firstSeen')}</div>
              <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 mt-0.5">{firstSeen}</div>
            </div>
          )}
          {lastSeen && (
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.lastSeen')}</div>
              <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 mt-0.5">{lastSeen}</div>
            </div>
          )}
        </div>

        {/* Sensor type badges */}
        {device.device_types && device.device_types.length > 0 && (
          <div className="mt-4 pt-4 border-t border-neutral-100 dark:border-neutral-800">
            <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-2">{t('devicePages.sensorTypes')}</div>
            <div className="flex flex-wrap gap-1.5">
              {device.device_types.map(type_ => (
                <span
                  key={type_}
                  className="text-xs px-1.5 py-0.5 rounded-full bg-blue-50 dark:bg-blue-900/20 text-blue-600 dark:text-blue-400"
                >
                  {deviceTypeBadgeLabel(type_, t)}
                </span>
              ))}
            </div>
          </div>
        )}
      </div>

      {/* Value rules: decisions key on the recording device, so only recorders get rules. */}
      {device.type === 'recorder' && <DeviceValueRulesSection deviceId={device.id} />}

      {/* Actions: Merge + Delete */}
      <div className="flex items-center gap-3">
        <button
          onClick={() => setShowMerge(s => !s)}
          className="flex items-center gap-1.5 px-3 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-800
                     text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100
                     hover:border-accent-400 dark:hover:border-accent-600 transition-all cursor-pointer"
        >
          <Merge className="w-4 h-4" />
          {t('devicePages.merge')}
        </button>
        <button
          onClick={() => {
            openModal({
              title: t('devicePages.deleteTitle', { name: displayName }),
              message: t('devicePages.deleteMessage'),
              buttons: [
                { label: t('common.cancel'), variant: 'default', onClick: () => {} },
                { label: t('devicePages.delete'), variant: 'destructive', onClick: () => deleteMutation.mutate() },
              ],
            })
          }}
          disabled={deleteMutation.isPending}
          className="flex items-center gap-1.5 px-3 py-2 rounded-lg text-sm border border-rose-200 dark:border-rose-800
                     text-rose-600 dark:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-900/20
                     transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <Trash2 className="w-4 h-4" />
          {t('devicePages.delete')}
        </button>
      </div>

      {/* Merge panel */}
      {showMerge && (
        <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-4">
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('devicePages.mergeWithOther')}
          </h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('devicePages.mergeDescription')}</p>
          <div className="flex items-center gap-3">
            <select
              value={mergeTargetId}
              onChange={e => setMergeTargetId(e.target.value)}
              className="flex-1 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900
                         text-neutral-900 dark:text-neutral-100 px-3 py-2"
            >
              <option value="">{t('devicePages.selectTargetDevice')}</option>
              {mergeTargets
                ?.filter(d => d.id !== id)
                .map(d => (
                  <option key={d.id} value={d.id}>
                    {hardwareDeviceOption(d, t, t('devicePages.unknown'))}
                    {d.serial_number ? ` (S/N: ${d.serial_number})` : ''}
                  </option>
                ))}
            </select>
            <button
              onClick={() => {
                if (!mergeTargetId) return
                openModal({
                  title: t('devicePages.mergeConfirmTitle'),
                  message: t('devicePages.irreversibleAction'),
                  buttons: [
                    { label: t('common.cancel'), variant: 'default', onClick: () => {} },
                    {
                      label: t('devicePages.merge'),
                      variant: 'destructive',
                      onClick: () => mergeMutation.mutate(mergeTargetId),
                    },
                  ],
                })
              }}
              disabled={!mergeTargetId || mergeMutation.isPending}
              className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600
                         transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {mergeMutation.isPending ? t('devicePages.merging') : t('devicePages.merge')}
            </button>
            <button
              onClick={() => {
                setShowMerge(false)
                setMergeTargetId('')
              }}
              className="px-3 py-2 rounded-lg text-sm text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
            >
              {t('common.cancel')}
            </button>
          </div>
        </div>
      )}

      <ActivityList query={activities} count={device.activity_count} />
    </div>
  )
}
