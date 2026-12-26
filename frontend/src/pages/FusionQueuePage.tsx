import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchRecordingGroups } from '@/api/recordingGroups'
import { type RecordingGroup } from '@/api/types'
import { getFusionQueue, rescanFusionQueue, type FusionQueueEntry, type FusionQueueResponse } from '@/api/importWizard'
import { useToast } from '@/lib/toast'
import DuplicateReviewPanel from '@/components/DuplicateReviewPanel'
import MergeRecordingGroupsDialog from '@/components/fusion/MergeRecordingGroupsDialog'
import FusionGroupContextDialog from '@/components/fusion/FusionGroupContextDialog'
import { useGroupRecordings } from '@/components/fusion/useGroupRecordings'
import { useKeepSeparate } from '@/components/fusion/useKeepSeparate'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { fusionPairGroups } from '@/lib/fusionPairGroups'
import { OPEN_PAIRS_LIMIT, openPairCountLabel } from '@/lib/openFusionPairs'
import { fmtDateCompact, fmtNumber } from '@/lib/format'
import { sportConflictTupleLabel } from '@/lib/sportConflict'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface CandidateRowProps {
  c: FusionQueueEntry
  onMergeGroups: (target: string, source: string) => void
  onKeepSeparate: (activityIdA: string, activityIdB: string) => void
  /** Shared by all rows: grouping one pair can settle others of the same trip. */
  grouping: ReturnType<typeof useGroupRecordings>
  /** An answer to one of the pairs is being stored or taken back, or the list reloaded after it. */
  locked: boolean
}

function CandidateRow({ c, onMergeGroups, onKeepSeparate, grouping, locked }: CandidateRowProps) {
  const { addToast } = useToast()
  const { t, i18n } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const navigate = useNavigate()
  const [showGroupDialog, setShowGroupDialog] = useState(false)

  const { createGroup, joinGroup } = grouping

  const pair = fusionPairGroups({
    activityIdA: c.activity_id_a,
    activityIdB: c.activity_id_b,
    groupIdA: c.group_id_a,
    groupIdB: c.group_id_b,
  })

  // Neither activity in a group: a new one. One in a group: the other joins it.
  async function handleGroupOnly() {
    if (pair.relation === 'different-groups') {
      if (c.group_id_a && c.group_id_b) onMergeGroups(c.group_id_a, c.group_id_b)
      return
    }
    const grouped =
      pair.relation === 'one-grouped'
        ? await joinGroup(pair.groupId, pair.externalActivityId)
        : await createGroup([c.activity_id_a, c.activity_id_b])
    if (grouped) addToast({ type: 'success', title: t('fusionGroupContext.toasts.grouped') })
  }

  function sportMeta(sportType: string, subType: string, isElectric: boolean, isIndoor: boolean, isVirtual: boolean) {
    return sportConflictTupleLabel({ sportType, subType, isElectric, isIndoor, isVirtual }, language)
  }

  function handleFusionClick() {
    if (pair.relation === 'ungrouped') {
      navigate(`/fusion?ids=${c.activity_id_a},${c.activity_id_b}`)
      return
    }
    setShowGroupDialog(true)
  }

  return (
    <>
      <div className="flex flex-col sm:flex-row items-start gap-x-4 gap-y-2 py-3 border-b border-neutral-100 dark:border-neutral-800 last:border-0">
        {/* In a column the text is as wide as the row, not as its longest title. */}
        <div className="w-full sm:w-auto sm:flex-1 min-w-0">
          <div className="flex flex-wrap gap-x-6 gap-y-1 text-sm">
            <div className="min-w-0">
              <div className="flex items-center gap-1.5">
                <p
                  className="font-medium text-neutral-900 dark:text-neutral-100 wrap-anywhere sm:truncate"
                  title={c.title_a || undefined}
                >
                  {c.title_a || t('workshopOperations.common.untitled')}
                </p>
                {(c.group_id_a ?? null) !== null && (
                  <span className="shrink-0 text-[10px] px-1.5 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400">
                    {t('workshopOperations.fusionQueue.groupBadge')}
                  </span>
                )}
              </div>
              <p className="text-xs text-neutral-400">
                {fmtDateCompact(c.started_at_a, null)} · {formatDistanceCompact(c.distance_m_a)} ·{' '}
                {sportMeta(c.sport_type_a, c.sub_type_a, c.is_electric_a, c.is_indoor_a, c.is_virtual_a)}
              </p>
            </div>
            <div className="text-neutral-400 self-center text-xs">↔</div>
            <div className="min-w-0">
              <div className="flex items-center gap-1.5">
                <p
                  className="font-medium text-neutral-900 dark:text-neutral-100 wrap-anywhere sm:truncate"
                  title={c.title_b || undefined}
                >
                  {c.title_b || t('workshopOperations.common.untitled')}
                </p>
                {(c.group_id_b ?? null) !== null && (
                  <span className="shrink-0 text-[10px] px-1.5 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400">
                    {t('workshopOperations.fusionQueue.groupBadge')}
                  </span>
                )}
              </div>
              <p className="text-xs text-neutral-400">
                {fmtDateCompact(c.started_at_b, null)} · {formatDistanceCompact(c.distance_m_b)} ·{' '}
                {sportMeta(c.sport_type_b, c.sub_type_b, c.is_electric_b, c.is_indoor_b, c.is_virtual_b)}
              </p>
            </div>
          </div>
          <p className="text-xs text-neutral-400 mt-1">
            {t('workshopOperations.fusionQueue.candidateMeta', {
              overlap: fmtNumber(c.overlap_percent, { maximumFractionDigits: 1 }),
              minutes: fmtNumber(Math.abs(c.time_diff_sec) / 60, 0),
            })}
          </p>
        </div>
        {/* A pair within one group is settled; only an outdated list shows it. */}
        {pair.relation !== 'same-group' && (
          <div className="flex flex-wrap items-center gap-2 sm:flex-shrink-0">
            <button
              onClick={handleGroupOnly}
              disabled={locked}
              className="cursor-pointer px-3 py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
              title={pair.relation === 'different-groups' ? undefined : t('fusionGroupContext.groupOnlyHint')}
            >
              {pair.relation === 'different-groups'
                ? t('workshopOperations.fusionQueue.mergeGroups')
                : t('workshopOperations.fusionQueue.groupOnly')}
            </button>
            <button
              onClick={() => onKeepSeparate(c.activity_id_a, c.activity_id_b)}
              disabled={locked}
              className="cursor-pointer px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
              title={t('workshopOperations.fusionQueue.dismissTitle')}
            >
              {t('workshopOperations.fusionQueue.dismiss')}
            </button>
            {/* A button in the look of a link: opens the form or a dialog, and waits like the others. */}
            <button
              onClick={handleFusionClick}
              disabled={locked}
              className="cursor-pointer py-1.5 text-xs text-accent-DEFAULT hover:underline disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {t('workshopOperations.fusionQueue.merge')}
            </button>
          </div>
        )}
      </div>

      {showGroupDialog && pair.relation !== 'same-group' && (
        <FusionGroupContextDialog
          activityIdA={c.activity_id_a}
          titleA={c.title_a}
          activityIdB={c.activity_id_b}
          titleB={c.title_b}
          groupIdA={c.group_id_a ?? null}
          groupIdB={c.group_id_b ?? null}
          onClose={() => setShowGroupDialog(false)}
        />
      )}
    </>
  )
}

function LoadFailed() {
  const { t } = useTranslation()
  return (
    <p role="alert" className="mt-2 text-sm text-red-600 dark:text-red-400">
      {t('workshopOperations.fusionQueue.loadFailed')}
    </p>
  )
}

export default function FusionQueuePage() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const grouping = useGroupRecordings()
  const [merging, setMerging] = useState<{ target: string; source: string } | null>(null)
  const { isSaving, keepSeparate } = useKeepSeparate()
  const pairsHeading = useRef<HTMLHeadingElement>(null)
  const focusAfterMerge = useRef<'pair' | 'queue' | null>(null)
  useEffect(() => {
    if (merging || !focusAfterMerge.current) return
    // The modal restores focus to its button. After a merge or a 404
    // the pair may disappear even after the dialog has closed.
    if (focusAfterMerge.current === 'queue' || document.activeElement === document.body) pairsHeading.current?.focus()
    focusAfterMerge.current = null
  }, [merging])

  const {
    data: groups,
    isPending: groupsLoading,
    isError: groupsFailed,
    refetch,
  } = useQuery<RecordingGroup[]>({
    queryKey: ['recording-groups'],
    queryFn: () => fetchRecordingGroups(50),
  })

  const computingPollsRef = useRef(0)
  const {
    data: queueData,
    isPending: queueLoading,
    isError: queueFailed,
  } = useQuery({
    queryKey: ['fusion-queue'],
    queryFn: () => getFusionQueue(OPEN_PAIRS_LIMIT),
    refetchInterval: query => {
      if (!query.state.data?.computing) {
        computingPollsRef.current = 0
        return false
      }
      computingPollsRef.current += 1
      return computingPollsRef.current <= 15 ? 2000 : 10000
    },
  })
  const queueItems = queueData?.items ?? []
  const queueComputing = queueData?.computing ?? false

  // When background fusion recomputation finishes on this page, refresh
  // recording groups even if SSE was unavailable or disconnected.
  const prevComputingRef = useRef(false)
  useEffect(() => {
    if (prevComputingRef.current && !queueComputing) {
      queryClient.invalidateQueries({ queryKey: ['recording-groups'] })
      queryClient.invalidateQueries({ queryKey: ['recording-groups-badge'] })
    }
    prevComputingRef.current = queueComputing
  }, [queueComputing, queryClient])

  function reloadLists() {
    refetch()
    invalidateOpenPairs(queryClient)
  }

  const rescan = useMutation({
    mutationFn: rescanFusionQueue,
    onSuccess: ({ computing }) => {
      // Shows the running comparison and starts the polling at once.
      queryClient.setQueryData<FusionQueueResponse>(['fusion-queue'], old => old && { ...old, computing })
      return queryClient.invalidateQueries({ queryKey: ['fusion-queue'] })
    },
    onError: () =>
      addToast({
        type: 'error',
        title: t('workshopOperations.fusionQueue.toasts.rescanFailedTitle'),
        message: t('workshopOperations.fusionQueue.toasts.rescanFailedMessage'),
        duration: 0,
      }),
  })

  return (
    <div className="max-w-5xl mx-auto space-y-6 py-8 px-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="min-w-64 flex-1">
          <h1 className="text-2xl font-bold text-neutral-900 dark:text-neutral-100">
            {t('workshopOperations.fusionQueue.title')}
          </h1>
          <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">
            {t('workshopOperations.fusionQueue.description')}
          </p>
        </div>
        <button
          type="button"
          onClick={() => rescan.mutate()}
          disabled={rescan.isPending || queueComputing}
          className="px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {t('workshopOperations.fusionQueue.rescan')}
        </button>
      </div>

      <section
        aria-labelledby="open-pairs-heading"
        className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5"
      >
        <div className="flex items-center justify-between gap-4">
          <h2
            ref={pairsHeading}
            tabIndex={-1}
            id="open-pairs-heading"
            className="text-base font-semibold text-neutral-900 dark:text-neutral-100"
          >
            {t('workshopOperations.fusionQueue.gpsSimilarityPairs')}{' '}
            {queueItems.length > 0 && (
              <span className="ml-1 text-sm font-normal text-neutral-500 dark:text-neutral-400">
                {openPairCountLabel(queueItems.length)}
              </span>
            )}
          </h2>
          {queueComputing && (
            <span className="text-xs text-neutral-400 animate-pulse">
              {t('workshopOperations.fusionQueue.computing')}
            </span>
          )}
        </div>

        {queueLoading && <p className="mt-2 text-sm text-neutral-400">{t('common.loading')}</p>}
        {queueFailed && <LoadFailed />}
        {queueData && !queueFailed && !queueComputing && queueItems.length === 0 && (
          <p className="mt-2 text-sm text-neutral-500 dark:text-neutral-400">
            {t('workshopOperations.fusionQueue.noGpsPairs')}
          </p>
        )}
        {queueItems.length > 0 && (
          <>
            <p className="mt-1 mb-2 text-sm text-neutral-500 dark:text-neutral-400">
              {t('workshopOperations.fusionQueue.openPairsHint')}
            </p>
            {queueItems.map(c => (
              <CandidateRow
                key={`${c.activity_id_a}-${c.activity_id_b}`}
                c={c}
                onKeepSeparate={keepSeparate}
                grouping={grouping}
                onMergeGroups={(target, source) => setMerging({ target, source })}
                locked={grouping.isGrouping || isSaving}
              />
            ))}
          </>
        )}
      </section>

      <section aria-labelledby="recording-groups-heading">
        <h2 id="recording-groups-heading" className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('workshopOperations.duplicateReview.groupedTitle')}
        </h2>
        {groupsLoading && (
          <div className="flex items-center justify-center py-12 text-neutral-400 text-sm">{t('common.loading')}</div>
        )}
        {groupsFailed && <LoadFailed />}
        {groups && !(groupsFailed && groups.length === 0) && <DuplicateReviewPanel groups={groups} />}
      </section>

      {/* For the whole page, so it is there without any group too. */}
      <div className="mb-8">
        <button
          onClick={reloadLists}
          className="cursor-pointer w-full border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 rounded-lg px-4 py-2 text-sm font-medium text-neutral-600 dark:text-neutral-400 transition-colors"
        >
          {t('workshopOperations.duplicateReview.refreshList')}
        </button>
      </div>

      {merging && (
        <MergeRecordingGroupsDialog
          {...merging}
          mergeGroups={grouping.mergeGroups}
          locked={grouping.isGrouping || isSaving}
          onClose={focus => {
            focusAfterMerge.current = focus
            setMerging(null)
          }}
        />
      )}
    </div>
  )
}
