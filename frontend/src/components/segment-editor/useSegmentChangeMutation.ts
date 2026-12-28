import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  updateSegment,
  type Segment,
  type SegmentFieldChange,
  type SegmentVersionChange,
  type UpdatedSegment,
  type UpdateSegmentPayload,
} from '@/api/segments'
import { ApiError, refusalDetail } from '@/api/client'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'
import { useToast } from '@/lib/toast'
import { useZoneConfirmation } from '@/hooks/useZoneConfirmation'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import {
  nextSegmentChangeDraft,
  segmentChangeRefusal,
  segmentVersionStartError,
  type NewVersionStartErrorReason,
  type SegmentChangeDraft,
  type SegmentChangeRefusal,
} from './SegmentChangeQuestion'

export interface SegmentSaveRequest {
  payload: UpdateSegmentPayload
  publish: boolean
}

export interface SegmentQuestionState extends SegmentSaveRequest {
  refusal: SegmentChangeRefusal
  manualOnly: boolean
}

export function isSegmentChangedError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.json?.code === 'segment_changed'
}

/** null when the server only asks something or reports a handled conflict: that is no generic error. */
export function saveErrorText(error: Error, t: TFunction): string | null {
  if (isPublishPrivacyConfirmationError(error) || segmentChangeRefusal(error) || isSegmentChangedError(error)) {
    return null
  }
  if (error instanceof ApiError) {
    if (error.json?.code === 'segment_settings_owner_only') return t('segmentEdit.settingsLocked')
    if (error.status === 403) return t('segmentEdit.errors.forbidden')
    if (error.status === 404) return t('segmentDetail.notFound')
  }
  const detail = refusalDetail(error)
  return detail ? t('segmentEdit.errors.saveWithDetail', { detail }) : t('segmentEdit.errors.save')
}

export function useSegmentConflictReload<T>(load: () => Promise<T>, onLoaded: (fresh: T) => void) {
  const qc = useQueryClient()
  const [reloading, setReloading] = useState(false)
  const [reloadError, setReloadError] = useState(false)

  async function reload() {
    setReloadError(false)
    invalidateSegmentResults(qc)
    setReloading(true)
    try {
      const fresh = await load()
      onLoaded(fresh)
    } catch {
      setReloadError(true)
    } finally {
      setReloading(false)
    }
  }

  return {
    reloading,
    reloadError,
    reload,
  }
}

type ManualBaseline = Pick<Segment, 'state' | 'current_version_valid_from_at' | 'versions_read_only'>

function buildManualQuestionState(
  baseline: ManualBaseline,
  payload: UpdateSegmentPayload = {},
  publish = false,
  changed: SegmentFieldChange[] = [],
): SegmentQuestionState {
  return {
    refusal: {
      changed,
      versions: 1,
      state: baseline.state,
      comparableDefault: false,
      currentVersionValidFromAt: baseline.current_version_valid_from_at ?? null,
      versionsReadOnly: baseline.versions_read_only,
    },
    payload,
    publish,
    manualOnly: true,
  }
}

interface UseSegmentChangeMutationOptions {
  segmentId: string
  save?: typeof updateSegment
  getState: () => string | undefined
  onSuccess: (updated: UpdatedSegment, request: SegmentSaveRequest) => void
  onConflict: () => void
  /** Keeps the question open on privacy-zone confirmation when false (defaults to closing it first). */
  closeQuestionOnZoneConfirm?: boolean
  /** Starts with the manual-only question open against this baseline (used by the Versions section). */
  initialManualBaseline?: ManualBaseline
}

/**
 * Shared mutation and question state for PUT /segments/{id} with
 * SegmentChangeQuestion, privacy-zone confirmation and 409 segment_changed
 * conflict handling.
 */
export function useSegmentChangeMutation({
  segmentId,
  save = updateSegment,
  getState,
  onSuccess,
  onConflict,
  closeQuestionOnZoneConfirm = true,
  initialManualBaseline,
}: UseSegmentChangeMutationOptions) {
  const qc = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const askAboutZone = useZoneConfirmation()

  const [question, setQuestion] = useState<SegmentQuestionState | null>(() =>
    initialManualBaseline ? buildManualQuestionState(initialManualBaseline) : null,
  )
  const [questionDraft, setQuestionDraft] = useState<SegmentChangeDraft | null>(() =>
    initialManualBaseline ? nextSegmentChangeDraft(null, false, true) : null,
  )
  const [serverDateError, setServerDateError] = useState<NewVersionStartErrorReason | null>(null)

  const saveMut = useMutation({
    mutationFn: ({ payload }: SegmentSaveRequest) => save(segmentId, payload),
    onSuccess: (updated, request) => {
      addToast({
        type: 'success',
        title: t('segmentEdit.toasts.updated'),
        ...(updated.recalculation_run_id ? { message: t('segmentEdit.toasts.recalculating') } : {}),
      })
      invalidateSegmentResults(qc)
      setQuestion(null)
      onSuccess(updated, request)
    },
    onError: (error, { payload, publish }) => {
      if (isSegmentChangedError(error)) {
        if (!initialManualBaseline) clearForConflict()
        onConflict()
        return
      }
      const startError = segmentVersionStartError(error)
      if (startError && startError !== 'not_before_end') {
        setServerDateError(startError)
        return
      }
      const refusal = segmentChangeRefusal(error)
      if (refusal) {
        setServerDateError(null)
        setQuestion({ refusal, payload, publish, manualOnly: false })
        setQuestionDraft(prev => nextSegmentChangeDraft(prev, refusal.comparableDefault, false))
        return
      }
      if (isPublishPrivacyConfirmationError(error)) {
        if (closeQuestionOnZoneConfirm) setQuestion(null)
        askAboutZone(error, () => saveMut.mutate({ payload: { ...payload, privacy_zone_confirmed: true }, publish }))
      }
    },
  })

  function withState(payload: UpdateSegmentPayload, stateOverride?: string): UpdateSegmentPayload {
    const state = stateOverride ?? getState()
    const needsState = Object.keys(payload).some(key => key !== 'name' && key !== 'description')
    return needsState && state ? { ...payload, state } : payload
  }

  function submit(payload: UpdateSegmentPayload, publish = false) {
    setServerDateError(null)
    saveMut.mutate({ payload: withState(payload), publish })
  }

  function openManualQuestion(
    baseline: ManualBaseline,
    payload: UpdateSegmentPayload = {},
    publish = false,
    changed: SegmentFieldChange[] = [],
  ) {
    setServerDateError(null)
    setQuestion(buildManualQuestionState(baseline, payload, publish, changed))
    setQuestionDraft(prev => nextSegmentChangeDraft(prev, false, true))
  }

  function answerQuestion(change: SegmentVersionChange) {
    if (!question) return
    setServerDateError(null)
    saveMut.mutate({
      payload: withState({ ...question.payload, version_change: change }, question.refusal.state),
      publish: question.publish,
    })
  }

  function updateDraft(next: SegmentChangeDraft) {
    if (questionDraft && next.validFromDay !== questionDraft.validFromDay) setServerDateError(null)
    setQuestionDraft(next)
  }

  function closeQuestion() {
    saveMut.reset()
    setServerDateError(null)
    setQuestion(null)
  }

  function clearForConflict() {
    setQuestion(null)
    setQuestionDraft(null)
    setServerDateError(null)
  }

  function rebaseManualQuestion(fresh: ManualBaseline) {
    saveMut.reset()
    setServerDateError(null)
    setQuestion(prev =>
      prev
        ? {
            ...prev,
            refusal: {
              ...prev.refusal,
              state: fresh.state,
              currentVersionValidFromAt: fresh.current_version_valid_from_at ?? null,
              versionsReadOnly: fresh.versions_read_only,
            },
          }
        : prev,
    )
    setQuestionDraft(prev => (prev ? { ...prev, comparable: false, comparableTouched: false } : prev))
  }

  const errorText = saveMut.error ? saveErrorText(saveMut.error, t) : null
  const questionSaveError = segmentVersionStartError(saveMut.error) ? null : errorText

  return {
    question,
    questionDraft,
    serverDateError,
    errorText,
    questionSaveError,
    isPending: saveMut.isPending,
    submit,
    openManualQuestion,
    answerQuestion,
    updateDraft,
    closeQuestion,
    rebaseManualQuestion,
  }
}
