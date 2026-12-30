import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { revertFusion } from '@/api/fusion'
import {
  dissolveRecordingGroup,
  releaseRecordings,
  type GroupOverview,
  type RecordingGroupDetail,
  type RecordingFusionResult,
} from '@/api/recordingGroups'
import ConfirmModal from '@/components/ConfirmModal'
import { displayActivityTitle } from '@/lib/activityTitle'
import { deviceLabel } from '@/lib/deviceUtils'
import { fmtDateTime } from '@/lib/format'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { isStaleRevert, recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useToast } from '@/lib/toast'

type Group = RecordingGroupDetail | GroupOverview

interface GroupActionsProps {
  group: Group
  className: string
  disabled: boolean
  unavailable?: string
  onDissolved: () => void
  onReverted?: () => void
}

interface Confirmation {
  group: Group
  result?: RecordingFusionResult
}

function resultName(result: RecordingFusionResult) {
  return result.display_title || fmtDateTime(result.started_at)
}

// The server supplies the targets in start order. Keep the exact label the
// user chose in the confirmation, even when two recordings share all details.
function useResultLabels(results: RecordingFusionResult[]) {
  const { formatDistanceCompact } = useUnitFormatters()
  const labels = results.map(result => {
    const name = resultName(result)
    if (!results.some(other => other !== result && resultName(other) === name)) return name
    const time = fmtDateTime(result.started_at)
    const distance = result.distance_m == null ? '' : formatDistanceCompact(result.distance_m)
    return [result.display_title, time, distance].filter(Boolean).join(' · ')
  })
  return results.map((result, index) => {
    const name = labels[index]
    const repeated = labels.indexOf(name) !== labels.lastIndexOf(name)
    return { ...result, display_title: repeated ? name + ' · #' + (index + 1) : name }
  })
}

interface DialogProps {
  isPending: boolean
  onClose: () => void
  onConfirm: () => void
  confirmDisabled?: boolean
}

export function RevertFusionDialog({ result, ...dialog }: DialogProps & { result: RecordingFusionResult }) {
  const { t } = useTranslation()
  return (
    <div className="wrap-anywhere">
      <ConfirmModal
        title={t('activityActions.revertFusionTitle')}
        message={t('activityActions.revertFusionWarning', { title: resultName(result) })}
        confirmLabel={t('activityActions.revertFusion')}
        {...dialog}
      />
    </div>
  )
}

function recordings(group: Group) {
  return 'recordings' in group ? group.recordings : (group.members ?? [])
}

function memberId(m: ReturnType<typeof recordings>[number]) {
  return 'activity_id' in m ? m.activity_id : m.id
}

function memberIds(group: Group) {
  return recordings(group).map(memberId)
}

function ReleasedRecordings({ group }: { group: Group }) {
  const { t } = useTranslation()
  return (
    <ul
      tabIndex={0}
      aria-label={t('workshopOperations.recordingGroup.release')}
      className="max-h-[40dvh] space-y-2 overflow-y-auto text-sm wrap-anywhere"
    >
      {recordings(group).map(m => {
        const id = memberId(m)
        if (!group.separation?.release_ids.includes(id)) return null
        return (
          <li key={id}>
            <span className="font-medium">{displayActivityTitle(m, t('common.untitled'))}</span>
            <span className="block text-xs text-neutral-600 dark:text-neutral-400">
              {fmtDateTime(m.started_at, m.timezone)}{' '}
              {m.recording_device_name || deviceLabel(m.source_device, m.source, m.original_file_format)}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

async function changeGroup({ group: shown, result }: Confirmation) {
  if (result) {
    await revertFusion(result.id)
    return
  }
  if (shown.separation?.action === 'release')
    return releaseRecordings(shown.id, memberIds(shown), shown.separation.release_ids)
  await dissolveRecordingGroup(shown.id)
}

// Keep the exact question and the member lists that opened it across background
// refreshes. A changed set requires a fresh confirmation.
export default function RecordingGroupActions({
  group,
  className,
  disabled,
  unavailable,
  onDissolved,
  onReverted,
}: GroupActionsProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const client = useQueryClient()
  const [question, ask] = useState<Confirmation>()
  const action = group.separation?.action
  const results = useResultLabels(group.separation?.revert_results ?? [])
  const change = useMutation({
    mutationFn: changeGroup,
    onSuccess: (response, { group: shown, result }) => {
      ask(undefined)
      if (result) onReverted?.()
      else if (response) client.setQueryData(['recording-group', shown.id], response.group)
      else onDissolved()
    },
    onError: (err, { group: shown, result }) => {
      if (result && isStaleRevert(err)) {
        ask(undefined)
        addToast({ type: 'error', title: t('recordingCards.changed'), duration: 0 })
        return
      }
      const fallback = result
        ? t('activityActions.toasts.revertFusionFailed')
        : shown.separation?.action === 'release'
          ? t('workshopOperations.recordingGroup.releaseFailed')
          : t('workshopOperations.recordingGroup.toasts.groupDissolveFailed')
      const text = recordingGroupErrorText(
        err,
        t,
        { title: fallback },
        shown.separation ? { title: t('groupMerge.busy') } : undefined,
      )
      addToast({ type: 'error', ...text, duration: 0 })
      if (
        err instanceof ApiError &&
        (err.json?.code === 'groups_changed' || err.json?.code === 'group_contains_fusion' || err.status === 404)
      )
        ask(undefined)
    },
    onSettled: (_, __, { group: shown, result }) =>
      invalidateAfterFusion(client, {
        recordingGroupId: shown.id,
        // A result can have sources outside the visible group.
        regroupedIds: result ? 'all' : memberIds(shown),
        activityIds: result ? [result.id, ...memberIds(shown)] : undefined,
      }),
  })

  const expired =
    !change.isPending &&
    !!question &&
    (action === 'blocked' ||
      (!!question.result && (action !== 'revert' || !results.some(r => r.id === question.result?.id))))
  useEffect(() => {
    if (!expired) return
    ask(undefined)
    addToast({ type: 'error', title: t('recordingCards.changed'), duration: 0 })
  }, [expired, addToast, t])

  if (action === 'blocked')
    return <p className="text-sm wrap-anywhere">{t('workshopOperations.recordingGroup.separationBlocked')}</p>
  const blocked = disabled || !!unavailable
  return (
    <>
      {action === 'revert' ? (
        results.map(result => (
          <button
            key={result.id}
            type="button"
            className={`${className} max-w-full wrap-anywhere`}
            disabled={blocked || change.isPending}
            onClick={() => ask({ group, result })}
          >
            {t('activityActions.revertFusion')}
            <span className="block text-xs font-normal">{resultName(result)}</span>
          </button>
        ))
      ) : (
        <button
          type="button"
          className={className}
          disabled={blocked || change.isPending}
          onClick={() => ask({ group })}
        >
          {action === 'release'
            ? t('workshopOperations.recordingGroup.release')
            : t('workshopOperations.recordingGroup.dissolveGroup')}
        </button>
      )}
      {/* The overview card uses content containment. Keep the dialog relative to the viewport. */}
      {question &&
        !expired &&
        createPortal(
          <GroupConfirmation
            question={question}
            isPending={change.isPending}
            confirmDisabled={blocked}
            unavailable={unavailable}
            onClose={() => {
              if (!change.isPending) ask(undefined)
            }}
            onConfirm={() => change.mutate(question)}
          />,
          document.body,
        )}
    </>
  )
}

function useGroupMessage(group: Group) {
  const { t } = useTranslation()
  if (group.separation?.action === 'release') return t('workshopOperations.recordingGroup.releaseEffect')
  const members = recordings(group)
  if (!group.separation && members.some(m => m.is_fused))
    return t('workshopOperations.recordingGroup.dissolveWithFusion')
  const message = t('workshopOperations.recordingGroup.dissolveWithoutFusion')
  return members.some(m => (m.fusion_source_count ?? 0) > 0)
    ? [message, t('workshopOperations.recordingGroup.externalSource')]
    : message
}

function GroupConfirmation({
  question: { group, result },
  unavailable,
  ...dialog
}: DialogProps & { question: Confirmation; unavailable?: string }) {
  const { t } = useTranslation()
  const message = useGroupMessage(group)
  if (result) return <RevertFusionDialog result={result} {...dialog} />
  const release = group.separation?.action === 'release'
  return (
    <ConfirmModal
      {...dialog}
      title={
        release
          ? t('workshopOperations.recordingGroup.releaseQuestion')
          : t('workshopOperations.recordingGroup.dissolveQuestion')
      }
      message={message}
      confirmLabel={
        release
          ? t('workshopOperations.recordingGroup.confirmRelease')
          : t('workshopOperations.recordingGroup.confirmDissolveYes')
      }
      confirmClass={release ? 'bg-accent-DEFAULT hover:bg-accent-600' : undefined}
    >
      {release && <ReleasedRecordings group={group} />}
      {unavailable && (
        <p role="status" className="text-sm">
          {unavailable}
        </p>
      )}
    </ConfirmModal>
  )
}
