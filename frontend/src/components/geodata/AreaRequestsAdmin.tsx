// Admin sub-tab "Daten": the area requests of the users. The admin switches
// requests on or off, filters the list (page by page) and decides:
// "Annehmen" opens the area dialog prefilled from the request (the area and
// the approval happen in one transaction); for a region that is an area
// already, "Gebiet bearbeiten" opens that area with the requested functions
// added and links the request on save. "Mit Gebiet verknüpfen" accepts a
// request with an area that already exists, "Ablehnen" declines it with an
// optional note. A request that was decided or withdrawn meanwhile reloads
// the list.
import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useId, useState } from 'react'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { ModalShell } from '@/components/ui/ModalShell'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { getAdminSettings, putAdminSettings } from '@/api/adminSettings'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import {
  GEODATA_ADMIN_REQUESTS_KEY,
  GEODATA_AREAS_KEY,
  GEO_REQUEST_API_ERRORS,
  GEO_REQUEST_NOTE_MAX,
  type GeoAdminAreaRequest,
  type GeoAdminRequestFilter,
  type GeoArea,
  approveGeoAreaRequest,
  declineGeoAreaRequest,
  fetchAdminGeoAreaRequests,
  geodataApiErrorCode,
} from '@/api/geodata'
import { areaRequestErrorText, areaRequestName, requestBBoxText, requestStatusLabel } from './areaRequestLabels'
import { areaName, featureList, formatDate } from './geodataLabels'

/** Setting that lets users ask for areas. */
export const REQUESTS_ENABLED_KEY = 'geodata.requests_enabled'

type Filter = GeoAdminRequestFilter | 'all'
const FILTERS: readonly Filter[] = ['pending', 'approved', 'declined', 'all']

const STATUS_CLASS: Record<string, string> = {
  pending: 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200',
  approved: 'bg-green-100 text-green-800 dark:bg-green-900/40 dark:text-green-200',
  declined: 'bg-neutral-200 text-neutral-700 dark:bg-neutral-700 dark:text-neutral-200',
}

const secondaryButton =
  'cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1 text-xs text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed'
const primaryButton =
  'cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-1 text-xs font-medium text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed'
const fieldClass =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1.5 text-sm text-neutral-900 dark:text-neutral-100'

/** Name of the requesting user: the display name, else the user name. */
export function requesterName(r: GeoAdminAreaRequest): string {
  return r.requester.display_name?.trim() || r.requester.username
}

/** An area is being removed: it takes no request any more. */
function isBeingDeleted(a: GeoArea): boolean {
  return a.requested_ops.includes('delete')
}

/** The area the requested catalogue region is already (one that is not being removed). */
export function requestRegionArea(r: GeoAdminAreaRequest, areas: readonly GeoArea[]): GeoArea | undefined {
  if (r.kind !== 'catalog' || !r.region_id) return undefined
  return areas.find(a => a.region_id === r.region_id && !isBeingDeleted(a))
}

function RequestsSwitch() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const hintId = useId()
  const { data: settings } = useQuery({ queryKey: ADMIN_SETTINGS_KEY, queryFn: getAdminSettings, staleTime: 60_000 })
  const field = settings?.geodata?.requests_enabled
  const save = useMutation({
    mutationFn: (enabled: boolean) => putAdminSettings({ [REQUESTS_ENABLED_KEY]: enabled ? 'true' : 'false' }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY }),
    onError: () => addToast({ type: 'error', title: t('geodata.requests.admin.enabledSaveFailed'), duration: 0 }),
  })
  // The switch shows the stored value only; the server default is off.
  const enabled = field?.value === 'true'
  return (
    <div className="flex items-start gap-3">
      <Toggle
        checked={enabled}
        disabled={!field || (field.locked ?? false) || save.isPending}
        onChange={next => save.mutate(next)}
        aria-label={t('geodata.requests.admin.enabledLabel')}
        aria-describedby={hintId}
      />
      <div>
        <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
          {t('geodata.requests.admin.enabledLabel')}
        </p>
        <p id={hintId} className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('geodata.requests.admin.enabledHint')}
        </p>
      </div>
    </div>
  )
}

type Decision = { kind: 'decline' | 'link'; request: GeoAdminAreaRequest }

function DecisionDialog({ decision, areas, onClose }: { decision: Decision; areas: GeoArea[]; onClose: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const areaId = useId()
  const noteId = useId()
  const noteHintId = useId()
  const { kind, request } = decision
  const user = requesterName(request)
  // An area that is being removed takes no request.
  const linkable = areas.filter(a => !isBeingDeleted(a))
  // An existing area of the requested catalogue region is the likely link.
  const suggested = requestRegionArea(request, linkable)?.id
  const [linkArea, setLinkArea] = useState(suggested ?? '')
  const [note, setNote] = useState('')
  const [error, setError] = useState<string | null>(null)

  const decide = useMutation({
    mutationFn: () => {
      const trimmed = note.trim() || undefined
      return kind === 'decline'
        ? declineGeoAreaRequest(request.id, trimmed)
        : approveGeoAreaRequest(request.id, linkArea, trimmed)
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: GEODATA_ADMIN_REQUESTS_KEY })
      if (kind === 'link') queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
      addToast({
        type: 'info',
        title: t(kind === 'decline' ? 'geodata.requests.admin.declined' : 'geodata.requests.admin.linked'),
      })
      onClose()
    },
    onError: err => {
      const code = geodataApiErrorCode(err)
      queryClient.invalidateQueries({ queryKey: GEODATA_ADMIN_REQUESTS_KEY })
      if (code === GEO_REQUEST_API_ERRORS.notPending || code === GEO_REQUEST_API_ERRORS.notFound) {
        // Decided or withdrawn meanwhile: the reloaded list shows how it stands.
        addToast({ type: 'warning', title: t('geodata.requests.admin.gone'), duration: 0 })
        onClose()
        return
      }
      if (code === GEO_REQUEST_API_ERRORS.areaNotFound) queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
      setError(areaRequestErrorText(err, 0))
    },
  })

  const canSubmit = !decide.isPending && (kind === 'decline' || linkArea !== '')
  return (
    <ModalShell onClose={onClose} maxWidth="max-w-md" ariaLabelledBy={titleId}>
      <div className="space-y-4">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t(kind === 'decline' ? 'geodata.requests.admin.declineTitle' : 'geodata.requests.admin.linkTitle')}
        </h2>
        <p className="text-sm text-neutral-600 dark:text-neutral-300">
          {kind === 'link'
            ? t('geodata.requests.admin.linkMessage', { user })
            : request.kind === 'catalog' && request.region_id
              ? t('geodata.requests.admin.declineMessage', { user, name: areaRequestName(request) })
              : t('geodata.requests.admin.declineMessageRectangle', { user })}
        </p>
        {kind === 'link' &&
          (linkable.length === 0 ? (
            <p className="text-sm text-amber-700 dark:text-amber-400">{t('geodata.requests.admin.linkNone')}</p>
          ) : (
            <div className="space-y-1">
              <label htmlFor={areaId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
                {t('geodata.requests.admin.linkArea')}
              </label>
              <select id={areaId} value={linkArea} onChange={e => setLinkArea(e.target.value)} className={fieldClass}>
                <option value="">{t('geodata.requests.admin.linkChoose')}</option>
                {linkable.map(a => (
                  <option key={a.id} value={a.id}>
                    {areaName(a)}
                  </option>
                ))}
              </select>
            </div>
          ))}
        <div className="space-y-1">
          <label htmlFor={noteId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
            {t(kind === 'decline' ? 'geodata.requests.admin.declineNote' : 'geodata.requests.admin.linkNote', { user })}
          </label>
          <DictationTextarea
            id={noteId}
            rows={3}
            maxLength={GEO_REQUEST_NOTE_MAX}
            value={note}
            onChange={e => setNote(e.target.value)}
            aria-describedby={noteHintId}
            className={fieldClass}
          />
          <p id={noteHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.requests.admin.declineNoteHint')}
          </p>
        </div>
        {error && (
          <p role="alert" className="text-sm text-red-700 dark:text-red-400">
            {error}
          </p>
        )}
        <div className="flex justify-end gap-2">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={!canSubmit}
            onClick={() => {
              setError(null)
              decide.mutate()
            }}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t(kind === 'decline' ? 'geodata.requests.admin.declineConfirm' : 'geodata.requests.admin.linkConfirm')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}

function AdminRequestRow({
  request,
  regionArea,
  canApprove,
  onApprove,
  onDecide,
}: {
  request: GeoAdminAreaRequest
  /** The area the requested region is already: the primary action edits it. */
  regionArea: GeoArea | undefined
  canApprove: boolean
  onApprove: (r: GeoAdminAreaRequest) => void
  onDecide: (d: Decision) => void
}) {
  const { t } = useTranslation()
  const user = requesterName(request)
  const shownUser = request.requester_deleted ? t('geodata.requests.admin.requesterDeleted', { user }) : user
  const name = areaRequestName(request)
  const decidedArea = request.area_label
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
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              className={primaryButton}
              disabled={!canApprove}
              title={canApprove ? undefined : t('geodata.requests.admin.needsSetup')}
              aria-label={t(regionArea ? 'geodata.requests.admin.editLabel' : 'geodata.requests.admin.approveLabel', {
                user,
              })}
              onClick={() => onApprove(request)}
            >
              {t(regionArea ? 'geodata.requests.admin.edit' : 'geodata.requests.admin.approve')}
            </button>
            <button
              type="button"
              className={secondaryButton}
              aria-label={t('geodata.requests.admin.linkLabel', { user })}
              onClick={() => onDecide({ kind: 'link', request })}
            >
              {t('geodata.requests.admin.link')}
            </button>
            <button
              type="button"
              className={secondaryButton}
              aria-label={t('geodata.requests.admin.declineLabel', { user })}
              onClick={() => onDecide({ kind: 'decline', request })}
            >
              {t('geodata.requests.admin.decline')}
            </button>
          </div>
        )}
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('geodata.requests.admin.requester', { user: shownUser })}{' '}
        {t('geodata.requests.admin.requestedAt', { date: formatDate(request.created_at) })}
        {' · '}
        {t('geodata.requests.list.features', { features: featureList(request.features) })}
      </p>
      {request.bbox && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{requestBBoxText(request.bbox)}</p>
      )}
      {request.note && (
        <p className="whitespace-pre-line text-xs text-neutral-600 dark:text-neutral-300">
          {t('geodata.requests.admin.note', { note: request.note })}
        </p>
      )}
      {request.status === 'approved' && (
        <p className="text-xs text-neutral-700 dark:text-neutral-200">
          {decidedArea
            ? t('geodata.requests.admin.decidedWithArea', { label: decidedArea })
            : t('geodata.requests.admin.decidedNoArea')}
          {request.decided_at && ` · ${t('geodata.requests.list.decidedAt', { date: formatDate(request.decided_at) })}`}
        </p>
      )}
      {request.status === 'declined' && request.decided_at && (
        <p className="text-xs text-neutral-700 dark:text-neutral-200">
          {t('geodata.requests.list.decidedAt', { date: formatDate(request.decided_at) })}
        </p>
      )}
      {request.decision_note && (
        <p className="whitespace-pre-line text-xs text-neutral-600 dark:text-neutral-300">
          {t('geodata.requests.admin.declinedNote', { note: request.decision_note })}
        </p>
      )}
    </li>
  )
}

export interface AreaRequestsAdminProps {
  /** Existing areas a request can be linked to. */
  areas: GeoArea[]
  /** Areas can be created now (the area dialog can open). */
  canApprove: boolean
  /**
   * Opens the area dialog for the request: adding its area, or editing the
   * area its region is already (see `requestRegionArea`).
   */
  onApprove: (request: GeoAdminAreaRequest) => void
}

export default function AreaRequestsAdmin({ areas, canApprove, onApprove }: AreaRequestsAdminProps) {
  const { t } = useTranslation()
  const filterId = useId()
  const [filter, setFilter] = useState<Filter>('pending')
  const [decision, setDecision] = useState<Decision | null>(null)
  const { data, isLoading, isError, hasNextPage, fetchNextPage, isFetchingNextPage } = useInfiniteQuery({
    queryKey: [...GEODATA_ADMIN_REQUESTS_KEY, filter],
    queryFn: ({ pageParam }) => fetchAdminGeoAreaRequests(filter === 'all' ? undefined : filter, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: last => last.next_cursor ?? undefined,
  })
  const requests = data?.pages.flatMap(p => p.requests) ?? []

  return (
    <SettingsSection title={t('geodata.requests.admin.title')} description={t('geodata.requests.admin.description')}>
      <RequestsSwitch />
      <div className="flex items-center gap-2">
        <label htmlFor={filterId} className="text-sm text-neutral-700 dark:text-neutral-300">
          {t('geodata.requests.admin.filter')}
        </label>
        <select
          id={filterId}
          value={filter}
          onChange={e => setFilter(e.target.value as Filter)}
          className="rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100"
        >
          {FILTERS.map(f => (
            <option key={f} value={f}>
              {t(`geodata.requests.admin.filterOptions.${f}`)}
            </option>
          ))}
        </select>
      </div>
      {isError ? (
        <p role="alert" className="text-sm text-red-700 dark:text-red-400">
          {t('geodata.requests.admin.loadError')}
        </p>
      ) : isLoading ? (
        <p className="text-sm text-neutral-500">{t('common.loading')}</p>
      ) : requests.length === 0 ? (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('geodata.requests.admin.empty')}</p>
      ) : (
        <ul className="divide-y divide-neutral-100 dark:divide-neutral-800/60">
          {requests.map(r => (
            <AdminRequestRow
              key={r.id}
              request={r}
              regionArea={requestRegionArea(r, areas)}
              canApprove={canApprove}
              onApprove={onApprove}
              onDecide={setDecision}
            />
          ))}
        </ul>
      )}
      {hasNextPage && (
        <button type="button" className={secondaryButton} disabled={isFetchingNextPage} onClick={() => fetchNextPage()}>
          {t('geodata.requests.admin.loadMore')}
        </button>
      )}
      {decision && <DecisionDialog decision={decision} areas={areas} onClose={() => setDecision(null)} />}
    </SettingsSection>
  )
}
