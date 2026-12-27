import { useId, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { ApiError } from '@/api/client'
import type { RecordingCase, RecordingCases } from '@/api/importWizard'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { displayActivityTitle } from '@/lib/activityTitle'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'
import { hasBothPrimaries, RecordingComparison, secondaryButton } from './RecordingCard'
import { useGroupLink, type useGroupRecordings } from './useGroupRecordings'

interface Props {
  initial: RecordingCase
  reload: () => Promise<RecordingCases | undefined>
  mergeGroups: ReturnType<typeof useGroupRecordings>['mergeGroups']
  locked: boolean
  onClose: (focus: 'pair' | 'queue') => void
}

export default function MergeRecordingGroupsDialog({ initial, reload, mergeGroups, locked, onClose }: Props) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const showGroup = useGroupLink()
  const titleId = useId()
  const descriptionId = useId()
  const list = useRef<HTMLDivElement>(null)
  // Never update a confirmation from background polling. After a conflict
  // only the result of a fresh read can replace both sides together.
  const [snapshot, setSnapshot] = useState<RecordingCase | null>(initial)
  const [reading, setReading] = useState(false)
  const [changed, setChanged] = useState(false)
  const [target, source] = initial.sides.map(side => side.group_id!)

  async function replaceSnapshot() {
    setSnapshot(null)
    setReading(true)
    const page = await reload()
    if (!list.current) return
    setReading(false)
    const next = page?.cases.find(item => item.key === initial.key)
    if (page && (!next || next.blocked)) {
      addToast({
        type: 'warning',
        title: next?.blocked ? t('recordingCards.blocked') : t('recordingCards.changed'),
        duration: 0,
      })
      onClose('queue')
      return
    }
    if (next) {
      setSnapshot(next)
      setChanged(true)
    }
    list.current.scrollTop = 0
    list.current.focus()
  }

  const merge = useMutation({
    mutationFn: (value: RecordingCase) =>
      mergeGroups(
        target,
        source,
        value.sides.flatMap(side => side.recordings.map(r => r.id)),
        replaceSnapshot,
      ),
    onSuccess: (group, value) => {
      const primary = value.sides.flatMap(side => side.recordings).find(r => r.id === group.primary_activity_id)
      showGroup(
        group.id,
        t('groupMerge.success'),
        primary && t('groupMerge.counts', { name: displayActivityTitle(primary, t('common.untitled')) }),
      )
      onClose('queue')
    },
    onError: err => {
      const code = err instanceof ApiError ? err.json?.code : undefined
      if (code === 'groups_changed' || code === 'primary_hidden' || code === 'fusion_busy') return
      const gone = err instanceof ApiError && err.status === 404
      const text = recordingGroupErrorText(err, t, { title: gone ? t('groupMerge.gone') : t('groupMerge.failed') })
      addToast({ type: 'error', ...text, duration: 0 })
      onClose(gone ? 'queue' : 'pair')
    },
  })
  const code = merge.error instanceof ApiError ? merge.error.json?.code : undefined
  const missingPrimary = snapshot && !hasBothPrimaries(snapshot)
  const primaryBlocked = missingPrimary || code === 'primary_hidden'
  const pending = merge.isPending || reading
  const ready = snapshot && !pending && !locked && !primaryBlocked

  return (
    <ModalShell
      onClose={() => {
        if (!merge.isPending) onClose('pair')
      }}
      ariaLabelledBy={titleId}
      ariaDescribedBy={descriptionId}
      maxWidth="max-w-3xl"
      className="flex max-h-[92dvh] w-[calc(100%-1.5rem)] flex-col overflow-hidden p-0 wrap-anywhere"
    >
      <h2 id={titleId} className="px-4 pt-4 text-lg font-semibold">
        {t('groupMerge.question')}
      </h2>
      <div
        ref={list}
        tabIndex={0}
        role="region"
        aria-label={t('workshopOperations.fusionQueue.title')}
        className="min-h-0 overflow-y-auto overscroll-contain px-4 pb-4 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-DEFAULT"
      >
        <p id={descriptionId} className="mt-1 mb-3 text-sm text-neutral-600 dark:text-neutral-300">
          {t('groupMerge.explanation')}
        </p>
        {reading ? (
          <p role="status" className="flex items-center gap-2">
            <Spinner />
            {t('common.loading')}
          </p>
        ) : snapshot ? (
          <RecordingComparison value={snapshot} />
        ) : (
          <div className="text-sm">
            <p role="alert" className="text-red-700 dark:text-red-300">
              {t('groupMerge.loadFailed')}
            </p>
            <button type="button" className={secondaryButton} disabled={pending} onClick={() => void replaceSnapshot()}>
              {t('common.retry')}
            </button>
          </div>
        )}
      </div>
      <div className="max-h-[45dvh] shrink-0 overflow-y-auto border-t border-neutral-200 p-3 dark:border-neutral-700">
        {changed && snapshot && (
          <p role="alert" className="mb-2 text-sm font-medium">
            {t(primaryBlocked ? 'recordingCards.changed' : 'groupMerge.changed')}
          </p>
        )}
        {code === 'fusion_busy' && (
          <p role="alert" className="mb-2 text-sm">
            {t('groupMerge.busy')}
          </p>
        )}
        {primaryBlocked && (
          <div role="alert" className="mb-2 text-sm">
            {missingPrimary ? t('groupMerge.noPrimary') : t('groupMerge.hidden')}
            <div className="mt-1 flex gap-4">
              {[target, source].map((id, i) => (
                <Link key={id} className="text-accent-DEFAULT underline" to={`/activities/group/${id}`}>
                  {t('groupMerge.group', { number: i + 1 })}
                </Link>
              ))}
            </div>
          </div>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" disabled={merge.isPending} onClick={() => onClose('pair')} className={secondaryButton}>
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={!ready}
            onClick={() => {
              if (ready) merge.mutate(snapshot)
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
