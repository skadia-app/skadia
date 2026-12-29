import { type FocusEvent, type Ref, startTransition, useEffect, useMemo, useRef, useState } from 'react'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGroupOverview, GROUP_PAGE_SIZE } from '@/api/recordingGroups'
import { getFusionCases, rescanFusionQueue, type RecordingCase, type RecordingCases } from '@/api/importWizard'
import { useToast } from '@/lib/toast'
import DuplicateReviewPanel from '@/components/DuplicateReviewPanel'
import { RecordingBlockers } from '@/components/fusion/RecordingBlockers'
import QueueJumpLinks, { type QueueSection } from '@/components/fusion/QueueJumpLinks'
import MergeRecordingGroupsDialog from '@/components/fusion/MergeRecordingGroupsDialog'
import { GroupSportPicks } from '@/components/fusion/RecordingGroupSport'
import { RecordingCard, secondaryButton } from '@/components/fusion/RecordingCard'
import { useGroupRecordings } from '@/components/fusion/useGroupRecordings'
import { useKeepSeparate } from '@/components/fusion/useKeepSeparate'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { fmtNumber } from '@/lib/format'

function LoadFailed({ retry }: { retry: () => void }) {
  const { t } = useTranslation()
  return (
    <div role="alert" className="flex flex-wrap items-center gap-2 text-sm text-red-700 dark:text-red-300">
      {t('workshopOperations.fusionQueue.loadFailed')}
      <button type="button" className={secondaryButton} onClick={retry}>
        {t('common.retry')}
      </button>
    </div>
  )
}

// Mount a screenful immediately. Including all off-screen tiles and GPS
// paths in one update can stall a phone for hundreds of milliseconds.
// Keep mounted cards in the document for keyboard and screen reader access.
function useCardLimit(count: number) {
  const [limit, setLimit] = useState(3)
  useEffect(() => {
    if (limit >= count) return
    const frame = requestAnimationFrame(() => startTransition(() => setLimit(limit + 3)))
    return () => cancelAnimationFrame(frame)
  }, [limit, count])
  return limit
}

function useGroupPages(questionCount?: number) {
  const questionsOnly = questionCount != null
  const { data, isPending, isError, isFetching, fetchNextPage, hasNextPage, refetch, isFetchNextPageError } =
    useInfiniteQuery({
      queryKey: ['recording-groups', 'overview', questionsOnly],
      enabled: questionCount !== 0,
      staleTime: questionsOnly ? 0 : undefined,
      initialPageParam: 0,
      queryFn: ({ pageParam, signal }) => fetchGroupOverview(pageParam, signal, questionsOnly),
      getNextPageParam: (last, _pages, offset) =>
        offset + GROUP_PAGE_SIZE < last.total ? offset + GROUP_PAGE_SIZE : undefined,
    })
  const pages = data?.pages ?? []
  const total = pages[0]?.total
  const groups = useMemo(() => {
    const byId = new Map(data?.pages.flatMap(page => page.groups.map(group => [group.id, group] as const)))
    return [...byId.values()]
  }, [data])
  // A changed total or order can shift every offset. With the same total, a
  // group on two pages means that another one was skipped. Re-read all loaded
  // pages once, then offer a retry if the list still moves during that read.
  const loaded = pages.reduce((sum, page) => sum + page.groups.length, 0)
  const inconsistent = groups.length < loaded || pages.some(page => page.total !== total)
  const repairing = useRef(false)
  useEffect(() => {
    if (!inconsistent) repairing.current = false
    else if (!isFetching && !isError && !repairing.current) {
      repairing.current = true
      void refetch()
    }
  }, [inconsistent, isFetching, isError, refetch])
  const failed = (isError && !isFetchNextPageError) || (inconsistent && repairing.current && !isFetching)
  return {
    groups,
    total: failed || inconsistent ? undefined : total,
    failed,
    loading: isPending || inconsistent,
    isFetching,
    isFetchNextPageError,
    fetchNextPage,
    hasNextPage,
    refetch,
  }
}

type GroupPageState = ReturnType<typeof useGroupPages>

function LoadMoreGroups({ page, rendering }: { page: GroupPageState; rendering: boolean }) {
  const { t } = useTranslation()
  if (page.isFetchNextPageError) return <LoadFailed retry={() => void page.fetchNextPage()} />
  if (!page.hasNextPage) return null
  const loading = page.isFetching || rendering
  return (
    <button
      type="button"
      className={secondaryButton + ' w-full'}
      disabled={loading}
      onClick={() => void page.fetchNextPage({ cancelRefetch: false })}
    >
      {loading ? t('common.loading') : t('recordingCards.more')}
    </button>
  )
}

function GroupCards({ page }: { page: GroupPageState }) {
  const { t } = useTranslation()
  const limit = useCardLimit(page.groups.length)
  const unavailable = page.failed
    ? t('workshopOperations.fusionQueue.loadFailed')
    : page.loading
      ? t('common.loading')
      : undefined
  return (
    <>
      {page.failed && <LoadFailed retry={() => void page.refetch()} />}
      {page.loading && !page.failed && <p role="status">{t('common.loading')}</p>}
      <DuplicateReviewPanel groups={page.groups.slice(0, limit)} unavailable={unavailable} />
      {!unavailable && <LoadMoreGroups page={page} rendering={limit < page.groups.length} />}
    </>
  )
}

function QueueHeading({ section, ref }: { section: QueueSection; ref?: Ref<HTMLHeadingElement> }) {
  return (
    <h2 ref={ref} tabIndex={-1} id={section.id} className="text-lg font-semibold">
      {section.label}{' '}
      {section.count != null && (
        <span className="font-normal text-neutral-600 dark:text-neutral-400">{fmtNumber(section.count)}</span>
      )}
    </h2>
  )
}

function Groups({
  page,
  questions,
  sport,
  grouped,
}: {
  page: GroupPageState
  questions: GroupPageState
  sport?: QueueSection
  grouped: QueueSection
}) {
  const allHeading = useRef<HTMLHeadingElement>(null)
  const focused = useRef<{ target: HTMLElement; section: HTMLElement; cards: HTMLElement[] } | null>(null)

  function rememberFocus({ currentTarget: section, target }: FocusEvent<HTMLElement>) {
    const all = Array.from(section.querySelectorAll('article'))
    const index = all.findIndex(card => card.contains(target))
    // Where focus may go, in order: this card, those after it, those before it.
    const cards = index < 0 ? [] : [...all.slice(index), ...all.slice(0, index).reverse()]
    focused.current = { target, section, cards }
  }

  // Stay on the card, or go on to the next one, or back one at the end.
  // Never take focus from a user who has moved on while the answer was saved.
  useEffect(() => {
    const previous = focused.current
    if (!previous || previous.target.isConnected) return
    const { section, cards } = previous
    const card = cards.find(candidate => candidate.isConnected)
    const control = card?.querySelector<HTMLElement>('input:checked:enabled, button:enabled')
    const moved = document.activeElement !== document.body
    // The same card without an enabled control is still saving the answer and
    // takes focus back itself.
    if (!moved && card && card === cards[0] && !control) return
    focused.current = null
    if (moved) return
    const heading = section.isConnected ? section.querySelector('h2') : allHeading.current
    const target = control ?? heading
    target?.focus()
  }, [sport?.count, questions.groups, page.groups])

  return (
    <GroupSportPicks>
      {sport && (
        <section aria-labelledby={sport.id} className="space-y-4" onFocusCapture={rememberFocus}>
          <QueueHeading section={sport} />
          <GroupCards page={questions} />
        </section>
      )}
      <section aria-labelledby={grouped.id} className="space-y-4" onFocusCapture={rememberFocus}>
        <QueueHeading ref={allHeading} section={grouped} />
        <GroupCards page={page} />
      </section>
    </GroupSportPicks>
  )
}

export default function FusionQueuePage() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const client = useQueryClient()
  const grouping = useGroupRecordings()
  const [merging, setMerging] = useState<RecordingCase | null>(null)
  const { isSaving, keepSeparate } = useKeepSeparate()
  const heading = useRef<HTMLHeadingElement>(null)
  const answerButton = useRef<HTMLButtonElement>(null)
  const locked = grouping.isGrouping || isSaving
  useEffect(() => {
    const trigger = answerButton.current
    if (locked || !trigger) return
    answerButton.current = null
    // A user may already be working elsewhere by the time the list returns.
    if (document.activeElement !== document.body && document.activeElement !== trigger) return
    const target = trigger.isConnected ? trigger : heading.current
    target?.focus({ preventScroll: true })
  }, [locked])

  const focusAfterMerge = useRef<'pair' | 'queue' | null>(null)
  useEffect(() => {
    if (merging || !focusAfterMerge.current) return
    if (focusAfterMerge.current === 'queue' || document.activeElement === document.body)
      heading.current?.focus({ preventScroll: true })
    focusAfterMerge.current = null
  }, [merging])

  const computingSince = useRef<number | null>(null)
  const queue = useQuery({
    queryKey: ['fusion-queue'],
    queryFn: ({ signal }) => getFusionCases(100, signal),
    refetchInterval: query => {
      if (!query.state.data?.computing) {
        computingSince.current = null
        return false
      }
      // Every render evaluates this again, so count responses, not calls.
      const responses = query.state.dataUpdateCount
      computingSince.current ??= responses
      return responses - computingSince.current < 15 ? 2000 : 10000
    },
  })
  const { data, isError, isPending } = queue
  const page = useGroupPages()
  const questionCount = data?.sport_question_count ?? 0
  const questions = useGroupPages(questionCount)
  const total = questionCount && (questions.total ?? questionCount)
  const open = {
    id: 'open-pairs-heading',
    label: t('workshopOperations.fusionQueue.gpsSimilarityPairs'),
    count: isError ? undefined : data?.total,
  }
  const sport =
    total > 0
      ? {
          id: 'sport-questions-heading',
          label: t('groupSport.heading'),
          count: questions.failed || (questions.total == null && isError) ? undefined : total,
        }
      : undefined
  const grouped = {
    id: 'recording-groups-heading',
    label: t('workshopOperations.duplicateReview.groupedTitle'),
    count: page.total,
  }
  const computing = data?.computing ?? false
  const limit = useCardLimit(data?.cases.length ?? 0)
  const wasComputing = useRef(false)
  useEffect(() => {
    if (wasComputing.current && !computing) {
      void client.invalidateQueries({ queryKey: ['recording-groups'] })
      void client.invalidateQueries({ queryKey: ['recording-groups-badge'] })
    }
    wasComputing.current = computing
  }, [computing, client])

  function reloadLists() {
    void client.invalidateQueries({ queryKey: ['recording-groups'] })
    void invalidateOpenPairs(client)
  }

  const rescan = useMutation({
    mutationFn: rescanFusionQueue,
    onSuccess: ({ computing }) => {
      client.setQueryData<RecordingCases>(['fusion-queue'], old => old && { ...old, computing })
      reloadLists()
    },
    onError: () =>
      addToast({
        type: 'error',
        title: t('workshopOperations.fusionQueue.toasts.rescanFailedTitle'),
        message: t('workshopOperations.fusionQueue.toasts.rescanFailedMessage'),
        duration: 0,
      }),
  })

  async function answer(item: RecordingCase, yes: boolean, trigger: HTMLButtonElement) {
    if (yes && item.kind === 'merge') {
      setMerging(item)
      return
    }
    answerButton.current = trigger
    const [a, b] = item.sides
    if (!yes) await keepSeparate(item.pairs)
    else if (b.group_id)
      await grouping.joinGroup(
        b.group_id,
        a.recordings[0].id,
        b.recordings.map(r => r.id),
      )
    else await grouping.createGroup([a.recordings[0].id, b.recordings[0].id])
  }
  return (
    <div className="mx-auto max-w-5xl space-y-7 py-6 sm:px-4">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-96">
          <h1 className="text-2xl font-bold wrap-anywhere">{t('workshopOperations.fusionQueue.title')}</h1>
          <p className="mt-1 text-sm text-neutral-600 dark:text-neutral-300">
            {t('workshopOperations.fusionQueue.description')}
          </p>
        </div>
        <button
          type="button"
          onClick={() => rescan.mutate()}
          disabled={rescan.isPending || computing}
          className={secondaryButton}
        >
          {t('workshopOperations.fusionQueue.rescan')}
        </button>
      </header>
      <QueueJumpLinks sections={sport ? [open, sport, grouped] : [open, grouped]} />
      <section aria-labelledby={open.id} className="space-y-4">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <QueueHeading ref={heading} section={open} />
          {computing && !isError && (
            <span role="status" className="text-sm">
              {t('workshopOperations.fusionQueue.computing')}
            </span>
          )}
        </div>
        {isPending ? (
          <p role="status">{t('common.loading')}</p>
        ) : isError ? (
          <LoadFailed retry={() => void queue.refetch()} />
        ) : (
          <>
            {!computing && !data.total && <p className="text-sm">{t('workshopOperations.fusionQueue.noGpsPairs')}</p>}
            {data.total > data.cases.length && (
              <p className="text-sm">{t('recordingCards.remaining', { count: data.cases.length })}</p>
            )}
            {data.cases.slice(0, limit).map(item => (
              <RecordingCard key={item.key} value={item}>
                {item.blocked && <RecordingBlockers item={item} />}
                <div className="flex flex-wrap gap-2">
                  {!item.blocked && (
                    <button
                      type="button"
                      onClick={event => void answer(item, true, event.currentTarget)}
                      disabled={locked}
                      className="cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      {item.kind === 'merge'
                        ? t('workshopOperations.fusionQueue.mergeGroups')
                        : t('workshopOperations.fusionQueue.groupOnly')}
                    </button>
                  )}
                  <button
                    type="button"
                    className={secondaryButton}
                    disabled={locked}
                    onClick={event => void answer(item, false, event.currentTarget)}
                  >
                    {t('workshopOperations.fusionQueue.dismiss')}
                  </button>
                </div>
              </RecordingCard>
            ))}
          </>
        )}
      </section>
      <Groups page={page} questions={questions} sport={sport} grouped={grouped} />
      <button type="button" onClick={reloadLists} className={secondaryButton + ' w-full'}>
        {t('workshopOperations.duplicateReview.refreshList')}
      </button>
      {merging && (
        <MergeRecordingGroupsDialog
          initial={merging}
          mergeGroups={grouping.mergeGroups}
          reload={async () => {
            const result = await queue.refetch({ cancelRefetch: false })
            return result.isSuccess && result.fetchStatus === 'idle' ? result.data : undefined
          }}
          locked={locked}
          onClose={focus => {
            focusAfterMerge.current = focus
            setMerging(null)
          }}
        />
      )}
    </div>
  )
}
