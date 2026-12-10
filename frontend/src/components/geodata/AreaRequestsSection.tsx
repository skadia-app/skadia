// Settings → "Karte & Geodaten": the user's own area requests. Shows the
// entry "Gebiet anfragen" while the server accepts requests, the limit of
// open requests, and the list of the user's requests with their decision.
// Rectangle and note are shown here to their owner only.
import { useEffect, useState } from 'react'
import { hashKey, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Plus } from 'lucide-react'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { i18n } from '@/i18n/i18n'
import { useToast } from '@/lib/toast'
import {
  GEODATA_REQUESTS_KEY,
  GEO_REQUEST_API_ERRORS,
  type GeoAreaRequest,
  fetchGeoAreaRequests,
  geodataApiErrorCode,
  withdrawGeoAreaRequest,
} from '@/api/geodata'
import AreaRequestDialog from './AreaRequestDialog'
import { areaRequestErrorText, areaRequestName, requestBBoxText, requestStatusLabel } from './areaRequestLabels'
import { featureList, formatDate } from './geodataLabels'

const STATUS_CLASS: Record<string, string> = {
  pending: 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200',
  approved: 'bg-green-100 text-green-800 dark:bg-green-900/40 dark:text-green-200',
  declined: 'bg-neutral-200 text-neutral-700 dark:bg-neutral-700 dark:text-neutral-200',
}

/** How an approved request's area stands, from the state the server derives. */
function approvedText(request: GeoAreaRequest): string {
  const label = request.area_label
  if (!label) return i18n.t('geodata.requests.list.approvedNoArea')
  switch (request.area_state) {
    case 'ready':
      return i18n.t('geodata.requests.list.approvedReady', { label })
    case 'failed':
      return i18n.t('geodata.requests.list.approvedFailed', { label })
    default:
      return i18n.t('geodata.requests.list.approvedPreparing', { label })
  }
}

/** Cache key of the unread notification count (kept current by the event stream). */
const UNREAD_NOTIFICATIONS_KEY = ['notifications', 'unread-count'] as const

function RequestRow({
  request,
  withdrawing,
  onWithdraw,
}: {
  request: GeoAreaRequest
  withdrawing: boolean
  onWithdraw: (r: GeoAreaRequest) => void
}) {
  const { t } = useTranslation()
  const name = areaRequestName(request)
  return (
    <li className="py-3 space-y-1 text-sm">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-neutral-900 dark:text-neutral-100">{name}</span>
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${STATUS_CLASS[request.status] ?? STATUS_CLASS.declined}`}
          >
            {requestStatusLabel(request.status)}
          </span>
        </div>
        {request.status === 'pending' && (
          <button
            type="button"
            disabled={withdrawing}
            aria-label={t('geodata.requests.list.withdrawLabel', { name })}
            onClick={() => onWithdraw(request)}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1 text-xs text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('geodata.requests.list.withdraw')}
          </button>
        )}
      </div>
      {request.bbox && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{requestBBoxText(request.bbox)}</p>
      )}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('geodata.requests.list.features', { features: featureList(request.features) })}
        {' · '}
        {request.decided_at
          ? t('geodata.requests.list.decidedAt', { date: formatDate(request.decided_at) })
          : t('geodata.requests.list.createdAt', { date: formatDate(request.created_at) })}
      </p>
      {request.note && (
        <p className="whitespace-pre-line text-xs text-neutral-600 dark:text-neutral-300">
          {t('geodata.requests.list.yourNote', { note: request.note })}
        </p>
      )}
      {request.decision_note && (
        <p className="whitespace-pre-line text-xs text-neutral-700 dark:text-neutral-200">
          {t('geodata.requests.list.decisionNote', { note: request.decision_note })}
        </p>
      )}
      {request.status === 'approved' && (
        <p className="text-xs text-neutral-700 dark:text-neutral-200">{approvedText(request)}</p>
      )}
    </li>
  )
}

/** Section "Gebiet anfragen" with the user's requests; hidden while there is nothing to show or do. */
export default function AreaRequestsSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [dialogOpen, setDialogOpen] = useState(false)
  const { data, isError } = useQuery({ queryKey: GEODATA_REQUESTS_KEY, queryFn: fetchGeoAreaRequests })

  // A new notification may be a decision on a request: reload the list when
  // the unread count (kept current by the event stream) grows.
  useEffect(() => {
    const unreadHash = hashKey(UNREAD_NOTIFICATIONS_KEY)
    const countOf = (data: unknown) => (data as { unread_count?: number } | undefined)?.unread_count
    let last = countOf(queryClient.getQueryData(UNREAD_NOTIFICATIONS_KEY))
    return queryClient.getQueryCache().subscribe(event => {
      if (event.type !== 'updated' || event.query.queryHash !== unreadHash) return
      const count = countOf(event.query.state.data)
      if (count === undefined) return
      if (last !== undefined && count > last) queryClient.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY })
      last = count
    })
  }, [queryClient])

  const withdraw = useMutation({
    mutationFn: (r: GeoAreaRequest) => withdrawGeoAreaRequest(r.id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY })
      addToast({ type: 'info', title: t('geodata.requests.list.withdrawn') })
    },
    onError: err => {
      const code = geodataApiErrorCode(err)
      // Gone or decided meanwhile: the list shows how it stands now.
      if (code === GEO_REQUEST_API_ERRORS.notFound || code === GEO_REQUEST_API_ERRORS.notPending) {
        queryClient.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY })
      }
      addToast({
        type: 'error',
        title: t('geodata.requests.list.withdrawFailed'),
        message: areaRequestErrorText(err, data?.max_pending ?? 0),
        duration: 0,
      })
    },
  })

  // Nothing loaded yet (or the first load failed): no section, since
  // requests may be switched off and the user may have none.
  if (!data) return null
  const requests = data.requests
  // Nothing to ask for and nothing asked before: no entry at all.
  if (!data.enabled && requests.length === 0) return null

  const pending = requests.filter(r => r.status === 'pending').length
  const atLimit = pending >= data.max_pending

  return (
    <SettingsSection
      title={t('geodata.requests.section.title')}
      description={t('geodata.requests.section.description')}
    >
      {isError && (
        <p role="status" className="text-sm text-amber-600 dark:text-amber-400">
          {t('geodata.requests.section.loadError')}
        </p>
      )}
      {data.enabled ? (
        <div className="space-y-2">
          <div className="flex flex-wrap items-center gap-3">
            <button
              type="button"
              disabled={atLimit}
              onClick={() => setDialogOpen(true)}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              <Plus size={15} aria-hidden="true" />
              {t('geodata.requests.button')}
            </button>
            <span className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('geodata.requests.section.pendingCount', { pending, max: data.max_pending })}
            </span>
          </div>
          {atLimit && (
            <p role="status" className="text-xs text-amber-700 dark:text-amber-400">
              {t('geodata.requests.section.limitReached', { max: data.max_pending })}
            </p>
          )}
        </div>
      ) : (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('geodata.requests.section.disabled')}</p>
      )}

      {requests.length > 0 && (
        <div>
          <h3 className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t('geodata.requests.section.listTitle')}
          </h3>
          <ul className="divide-y divide-neutral-100 dark:divide-neutral-800/60">
            {requests.map(r => (
              <RequestRow
                key={r.id}
                request={r}
                withdrawing={withdraw.isPending && withdraw.variables?.id === r.id}
                onWithdraw={x => withdraw.mutate(x)}
              />
            ))}
          </ul>
        </div>
      )}

      {dialogOpen && (
        <AreaRequestDialog
          maxPending={data.max_pending}
          maxSqDeg={data.max_bbox_sq_deg}
          onClose={() => setDialogOpen(false)}
        />
      )}
    </SettingsSection>
  )
}
