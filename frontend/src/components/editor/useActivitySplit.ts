import { useCallback, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { fetchActivity, isAlreadySplit, isSplitAccepted, splitActivity, type SplitResult } from '@/api/activities'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { Activity } from '@/api/types'
import { valueErrorCode, type ValueCheck, type ValueTransitionSplit } from '@/api/valueCheck'
import { expectChange } from '@/hooks/useActivityValueCheck'
import { useToast } from '@/lib/toast'
import { invalidateAfterSplit, invalidateValueCheck } from '@/lib/valueCheckInvalidation'
import { transitionFailureKey } from '@/lib/valueCheckLabels'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'

/** Refusal of a plain split while the elevation comes from the elevation model. */
export interface SplitRefusal {
  available: boolean
  reason?: string
}

/** A one-step split this editor follows until its outcome is known. */
interface TrackedSplit {
  newActivityId: string
  splitAt: string
  /** Value check at the time of the 202; a later object is a fresh read. */
  baseline: ValueCheck | null | undefined
  /** The split was seen in the value check (pending). */
  seen: boolean
  /** `split.done` was seen true. */
  sawDone: boolean
  /** Part 2 is being looked up after the transition vanished unseen. */
  resolving: boolean
  /**
   * Started elsewhere (another tab, or before this editor opened): the
   * outcome links part 2 instead of navigating away from the editor.
   */
  adopted: boolean
}

interface SplitVars {
  splitAt: string
  reapply: boolean
}

const sameInstant = (a: string, b: string) => {
  const ta = new Date(a).getTime()
  return !Number.isNaN(ta) && ta === new Date(b).getTime()
}

function matches(split: ValueTransitionSplit, tracked: TrackedSplit): boolean {
  return split.new_activity_id === tracked.newActivityId || sameInstant(split.split_at, tracked.splitAt)
}

function refusalOf(err: unknown): SplitRefusal | null {
  if (!(err instanceof ApiError) || err.status !== 422) return null
  if (valueErrorCode(err) !== 'split_requires_recorded_altitude') return null
  const raw = err.json?.reapply_elevation_model
  if (typeof raw !== 'object' || raw === null) return { available: false }
  const r = raw as { available?: unknown; reason?: unknown }
  return {
    available: r.available === true,
    reason: typeof r.reason === 'string' ? r.reason : undefined,
  }
}

/**
 * Split flow of the editor: a plain split (201), the refusal while the
 * elevation comes from the elevation model (422) with the one-step retry
 * (202), and the outcome of that background split from the value check
 * (`elevation.transition.split`). Only a split started here navigates to
 * part 2 when done; a split started elsewhere ends with a link to it.
 */
export function useActivitySplit(activity: Activity, valueCheck: ValueCheck | null | undefined) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const id = activity.id
  // The group's members show sibling values: their details are refreshed with
  // both parts. Same query as the editor page, so this reads its cache.
  const { data: recordingGroup } = useQuery({
    queryKey: ['recording-group', activity.recording_group_id],
    queryFn: () => fetchRecordingGroup(activity.recording_group_id!),
    enabled: !!activity.recording_group_id,
    staleTime: 5 * 60 * 1000,
  })
  const ctx = {
    groupId: activity.recording_group_id ?? undefined,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity.parent_id ?? undefined,
  }
  const ctxRef = useRef(ctx)
  ctxRef.current = ctx
  // Latest value check for the 202 baseline (mutation callbacks keep the
  // options of the render that called mutate).
  const valueCheckRef = useRef(valueCheck)
  valueCheckRef.current = valueCheck

  // The split point of the current confirm; the one-step retry re-sends this
  // exact string, never a recomputed one.
  const [splitAt, setSplitAt] = useState<string | null>(null)
  const [refusal, setRefusal] = useState<SplitRefusal | null>(null)
  const [tracked, setTracked] = useState<TrackedSplit | null>(null)

  const reset = useCallback(() => {
    setSplitAt(null)
    setRefusal(null)
  }, [])

  const finishDone = useCallback(
    (newId: string, adopted: boolean) => {
      invalidateAfterSplit(qc, id, newId, ctxRef.current)
      if (adopted) {
        addToast({
          type: 'success',
          title: t('mapEditor.trimSplit.toast.splitSuccessTitle'),
          duration: 0,
          action: { label: t('valueCheck.notice.actions.openPart2'), onClick: () => navigate(`/activities/${newId}`) },
        })
        return
      }
      addToast({
        type: 'success',
        title: t('mapEditor.trimSplit.toast.splitSuccessTitle'),
        message: t('mapEditor.trimSplit.toast.splitSuccessMessage'),
      })
      navigate(`/activities/${newId}`)
    },
    [qc, id, addToast, t, navigate],
  )

  const mutation = useMutation<SplitResult, unknown, SplitVars>({
    mutationFn: vars =>
      splitActivity(
        id,
        vars.reapply ? { split_at: vars.splitAt, reapply_elevation_model: true } : { split_at: vars.splitAt },
      ),
    onSuccess: (result, vars) => {
      if (isAlreadySplit(result)) {
        qc.invalidateQueries({ queryKey: ['activity', id] })
        addToast({ type: 'info', title: t('valueCheck.split.alreadySplit') })
        reset()
        return
      }
      if (isSplitAccepted(result)) {
        setRefusal(null)
        setTracked({
          newActivityId: result.new_activity_id,
          splitAt: sameInstant(result.split_at, vars.splitAt) ? vars.splitAt : result.split_at,
          baseline: valueCheckRef.current,
          seen: false,
          sawDone: false,
          resolving: false,
          adopted: false,
        })
        expectChange(qc, id)
        invalidateValueCheck(qc, id)
        return
      }
      qc.invalidateQueries({ queryKey: ['activity', id] })
      addToast({
        type: 'success',
        title: t('mapEditor.trimSplit.toast.splitSuccessTitle'),
        message: t('mapEditor.trimSplit.toast.splitSuccessMessage'),
      })
      navigate(`/activities/${result.new_activity_id}`)
    },
    onError: err => {
      const r = refusalOf(err)
      if (r) {
        setRefusal(r)
        return
      }
      if (err instanceof ApiError && err.status === 409 && valueErrorCode(err) === 'split_in_progress') {
        addToast({ type: 'info', title: t('valueCheck.split.inProgress') })
        expectChange(qc, id)
        invalidateValueCheck(qc, id)
        reset()
        return
      }
      if (err instanceof ApiError && err.status === 409 && valueErrorCode(err) === 'value_transition_pending') {
        // A pending switch-back from the elevation model: the split waits for it.
        addToast({ type: 'info', title: t('valueCheck.split.waitsForElevationChange') })
        invalidateValueCheck(qc, id)
        reset()
        return
      }
      if (err instanceof ApiError && err.json?.code === 'fusion_busy') {
        addToast({
          type: 'info',
          ...recordingGroupErrorText(err, t, { title: t('mapEditor.trimSplit.toast.splitFailed') }),
        })
        reset()
        return
      }
      addToast({ type: 'error', title: t('mapEditor.trimSplit.toast.splitFailed'), message: String(err), duration: 0 })
      reset()
    },
  })

  /** Starts the plain split at `at` (an RFC3339 string computed once per confirm). */
  const start = useCallback(
    (at: string) => {
      setRefusal(null)
      setSplitAt(at)
      mutation.mutate({ splitAt: at, reapply: false })
    },
    [mutation],
  )

  /** Retries the refused split in one step, with the same split point. */
  const startOneStep = useCallback(() => {
    if (splitAt) mutation.mutate({ splitAt, reapply: true })
  }, [splitAt, mutation])

  // Follow the split: adopt a pending split shown by the value check (409,
  // or a split started before the page was opened) and settle the outcome.
  const transition = valueCheck?.elevation.transition ?? null
  const split = transition?.split ?? null
  useEffect(() => {
    if (!tracked) {
      if (split && transition?.state === 'pending') {
        setTracked({
          newActivityId: split.new_activity_id,
          splitAt: split.split_at,
          baseline: undefined,
          seen: true,
          sawDone: split.done,
          resolving: false,
          adopted: true,
        })
      }
      return
    }
    if (tracked.resolving) return
    const ours = split && matches(split, tracked) ? split : null
    if (ours && transition) {
      if (transition.state === 'failed') {
        setTracked(null)
        reset()
        const reason = t(transitionFailureKey(transition.failed_code))
        if (ours.done) {
          const newId = ours.new_activity_id
          invalidateAfterSplit(qc, id, newId, ctxRef.current)
          if (tracked.adopted) {
            addToast({
              type: 'warning',
              title: t('valueCheck.notice.title.splitFailedAfter'),
              message: reason,
              duration: 0,
              action: {
                label: t('valueCheck.notice.actions.openPart2'),
                onClick: () => navigate(`/activities/${newId}`),
              },
            })
          } else {
            addToast({ type: 'warning', title: t('valueCheck.notice.title.splitFailedAfter'), message: reason })
            navigate(`/activities/${newId}`)
          }
        } else {
          addToast({
            type: 'error',
            title: t('valueCheck.notice.title.splitFailedBefore'),
            message: reason,
            duration: 0,
          })
        }
        return
      }
      if (!tracked.seen || (ours.done && !tracked.sawDone)) {
        setTracked({ ...tracked, seen: true, sawDone: tracked.sawDone || ours.done })
      }
      return
    }
    // No split transition (any more): wait for a read newer than the 202.
    if (!tracked.seen && valueCheck === tracked.baseline) return
    if (valueCheck === undefined) return
    if (tracked.sawDone) {
      setTracked(null)
      reset()
      finishDone(tracked.newActivityId, tracked.adopted)
      return
    }
    // Gone without `done` seen: part 2 decides whether the split happened.
    const newId = tracked.newActivityId
    const adopted = tracked.adopted
    setTracked({ ...tracked, resolving: true })
    fetchActivity(newId).then(
      () => {
        setTracked(null)
        reset()
        finishDone(newId, adopted)
      },
      (err: unknown) => {
        setTracked(null)
        reset()
        if (err instanceof ApiError && err.status === 404) {
          addToast({ type: 'info', title: t('valueCheck.split.notFound') })
        } else {
          addToast({
            type: 'error',
            title: t('mapEditor.trimSplit.toast.splitFailed'),
            message: String(err),
            duration: 0,
          })
        }
      },
    )
  }, [tracked, split, transition, valueCheck, qc, id, t, addToast, navigate, reset, finishDone])

  const pendingDem = !split && transition?.state === 'pending' && transition.target_source === 'dem'

  return {
    start,
    startOneStep,
    reset,
    refusal,
    pendingDem,
    running: tracked !== null,
    /** Split point of the split being followed (RFC3339), for the controls. */
    runningSplitAt: tracked?.splitAt ?? null,
    isPending: mutation.isPending,
  }
}
