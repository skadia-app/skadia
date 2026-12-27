import { useEffect, useEffectEvent, useId, useRef } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link, useNavigate } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { RecordingGroupMember } from '@/api/types'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { FALLBACK_LANGUAGE, isSupportedLanguage } from '@/i18n/languages'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDate } from '@/lib/format'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { activitySportTuple, sportConflictTupleLabel } from '@/lib/sportConflict'
import { useToast } from '@/lib/toast'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { useGroupRecordings } from './useGroupRecordings'

const MERGE_TOASTS = 'recording-group-merge'

interface Props {
  target: string
  source: string
  mergeGroups: ReturnType<typeof useGroupRecordings>['mergeGroups']
  locked: boolean
  onClose: (focus: 'pair' | 'queue') => void
}

function Recording({ member }: { member: RecordingGroupMember }) {
  const { t, i18n } = useTranslation()
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  return (
    <li className="py-2 text-sm wrap-anywhere">
      <p className="font-medium">{displayActivityTitle(member, t('common.untitled'))}</p>
      <div className="flex flex-wrap justify-between gap-x-3 text-xs text-neutral-600 dark:text-neutral-300">
        <span>{member.sport_type ? sportConflictTupleLabel(activitySportTuple(member), language) : '—'}</span>
        <span>
          {member.started_at
            ? fmtDate(member.started_at, { dateStyle: 'short', timeStyle: 'short' }, member.timezone, i18n.language)
            : '—'}
        </span>
      </div>
      <div className="flex flex-wrap gap-x-4 text-xs tabular-nums">
        <span>
          <span className="sr-only">{t('analyticsTrainingStats.metrics.distance')} </span>
          {formatDistanceCompact(member.distance_m, 2)}
        </span>
        <span>
          <span className="sr-only">{t('analyticsTrainingStats.metrics.elevationGain')} </span>
          <span aria-hidden="true">↑ </span>
          {formatElevation(member.elevation_gain_m)}
        </span>
      </div>
    </li>
  )
}

export default function MergeRecordingGroupsDialog({ target, source, mergeGroups, locked, onClose }: Props) {
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const navigate = useNavigate()
  const client = useQueryClient()
  const titleId = useId()
  const descriptionId = useId()
  const list = useRef<HTMLDivElement>(null)

  // Keep the exact confirmation snapshot through background refreshes. A
  // conflict replaces both sides together, never one side of the old list.
  const snapshot = useQuery({
    queryKey: ['recording-group', target, 'merge', source],
    // An initial error has no static data yet. Refresh the queue without
    // retrying this request until the user explicitly asks for it.
    enabled: query => query.state.status !== 'error',
    queryFn: async () => {
      const groups = await Promise.all([fetchRecordingGroup(target), fetchRecordingGroup(source)])
      // The two detail reads may straddle another change. Never offer a
      // confirmation for a group without its primary in the list.
      if (groups.some(group => !group.members?.some(m => m.activity_id === group.primary_activity_id))) {
        throw new Error('Incomplete recording group')
      }
      return groups
    },
    staleTime: 'static',
    gcTime: 0,
    retry: false,
  })
  const showError = (error: unknown) => {
    const gone = error instanceof ApiError && error.status === 404
    const text = recordingGroupErrorText(
      error,
      t,
      { title: gone ? t('groupMerge.gone') : t('groupMerge.failed') },
      { title: t('groupMerge.busy') },
    )
    addToast({ type: 'error', ...text, duration: 0 })
    onClose(gone ? 'queue' : 'pair')
  }
  const onLoadFailed = useEffectEvent((error: Error) => {
    invalidateAfterFusion(client, {})
    if (error instanceof ApiError && error.status === 404) showError(error)
  })
  useEffect(() => {
    if (snapshot.isError) onLoadFailed(snapshot.error)
  }, [snapshot.isError, snapshot.error])

  const merge = useMutation({
    mutationFn: (members: RecordingGroupMember[]) =>
      mergeGroups(
        target,
        source,
        members.map(m => m.activity_id),
      ),
    onSuccess: (group, members) => {
      const primary = members.find(m => m.activity_id === group.primary_activity_id)
      // The previous link may point to the group that just disappeared.
      clearGroup(MERGE_TOASTS)
      addToast({
        type: 'success',
        group: MERGE_TOASTS,
        title: t('groupMerge.success'),
        message: primary && t('groupMerge.counts', { name: displayActivityTitle(primary, t('common.untitled')) }),
        // The triggering row disappears. Keep the link available for keyboard navigation.
        duration: 0,
        action: {
          label: t('workshopOperations.duplicateReview.viewGroup'),
          onClick: () => navigate(`/activities/group/${group.id}`),
        },
      })
      onClose('queue')
    },
    onError: async err => {
      const code = err instanceof ApiError ? err.json?.code : undefined
      if (code === 'groups_changed') {
        await snapshot.refetch()
        if (list.current) {
          list.current.scrollTop = 0
          list.current.focus()
        }
        return
      }
      if (code === 'primary_hidden') return
      showError(err)
    },
  })
  const code = merge.error instanceof ApiError ? merge.error.json?.code : undefined
  const ready = snapshot.isSuccess && !snapshot.isFetching && !locked && !merge.isPending
  const hidden = code === 'primary_hidden'

  return (
    <ModalShell
      onClose={() => {
        if (!merge.isPending) onClose('pair')
      }}
      ariaLabelledBy={titleId}
      ariaDescribedBy={descriptionId}
      className="flex max-h-[92dvh] w-[calc(100%-1.5rem)] flex-col overflow-hidden p-0"
    >
      <h2 id={titleId} className="px-4 pt-4 text-lg font-semibold">
        {t('groupMerge.question')}
      </h2>
      <div
        ref={list}
        tabIndex={0}
        role="region"
        aria-label={t('workshopOperations.fusionQueue.title')}
        className="min-h-0 overflow-y-auto overscroll-contain px-4 pb-2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-DEFAULT"
      >
        <p id={descriptionId} className="mt-1 text-sm text-neutral-600 dark:text-neutral-300">
          {t('groupMerge.explanation')}
        </p>
        {snapshot.isError ? (
          <div className="mt-3 text-sm">
            <p role="alert" className="text-red-700 dark:text-red-300">
              {t('groupMerge.loadFailed')}
            </p>
            <button
              type="button"
              className="mt-2 cursor-pointer text-accent-DEFAULT hover:underline"
              disabled={snapshot.isFetching}
              onClick={() => void snapshot.refetch()}
            >
              {t('common.retry')}
            </button>
          </div>
        ) : snapshot.isPending || snapshot.isFetching ? (
          <p role="status" className="mt-4 flex items-center gap-2 text-sm">
            <Spinner />
            {t('common.loading')}
          </p>
        ) : (
          snapshot.data.map((group, index) => (
            <section key={group.id} className="mt-4">
              <h3 className="flex flex-wrap items-baseline justify-between gap-x-2 border-b border-neutral-200 pb-1 text-sm font-semibold dark:border-neutral-700">
                {t('groupMerge.group', { number: index + 1 })}
                <span className="text-xs font-normal text-neutral-600 dark:text-neutral-400">
                  {t('workshopOperations.recordingGroup.recordingCount', { count: group.members.length })}
                </span>
              </h3>
              <ul className="divide-y divide-neutral-100 dark:divide-neutral-800">
                {group.members.map(member => (
                  <Recording key={member.activity_id} member={member} />
                ))}
              </ul>
            </section>
          ))
        )}
      </div>
      <div className="border-t border-neutral-200 p-4 dark:border-neutral-700">
        {code === 'groups_changed' && !snapshot.isError && (
          <p role="alert" className="mb-3 text-sm font-medium">
            {t('groupMerge.changed')}
          </p>
        )}
        {hidden && (
          <div role="alert" className="mb-3 text-sm">
            {t('groupMerge.hidden')}
            <div className="mt-1 flex gap-4">
              {[target, source].map((id, index) => (
                <Link key={id} className="text-accent-DEFAULT underline" to={`/activities/group/${id}`}>
                  {t('groupMerge.group', { number: index + 1 })}
                </Link>
              ))}
            </div>
          </div>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button
            type="button"
            disabled={merge.isPending}
            onClick={() => onClose('pair')}
            className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-2 text-sm font-medium text-neutral-700 hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={!ready || hidden}
            onClick={() => {
              if (ready) merge.mutate(snapshot.data.flatMap(group => group.members))
            }}
            className="flex cursor-pointer items-center gap-2 rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {merge.isPending && <Spinner />}
            {t('workshopOperations.fusionQueue.mergeGroups')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
