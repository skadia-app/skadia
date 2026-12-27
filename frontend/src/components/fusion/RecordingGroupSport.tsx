import { useEffect, useId, useState } from 'react'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import {
  keepGroupSports,
  setGroupSportType,
  type RecordingSport,
  type RecordingSportQuestion,
} from '@/api/recordingGroups'
import { FALLBACK_LANGUAGE, isSupportedLanguage } from '@/i18n/languages'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { activitySportTuple, sportConflictTupleLabel } from '@/lib/sportConflict'
import { invalidateAfterSportAnswer } from '@/lib/sportConflictInvalidation'
import { useToast } from '@/lib/toast'
import { secondaryButton } from './RecordingCard'

type Answer = { sport: RecordingSport } | { choices: RecordingSport[] }

export function useGroupSport(groupId: string, question?: RecordingSportQuestion | null) {
  const client = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [pick, setPick] = useState<{ choices: string; key: string } | null>(null)
  // Reordering a page or changing the primary recording may change the
  // suggestion, but does not change the set of options the user saw.
  const choices = question && JSON.stringify([groupId, question.choices.map(sportKey).sort()])
  const selected = pick && pick.choices === choices ? question?.choices.find(s => sportKey(s) === pick.key) : null
  useEffect(() => {
    if (pick && pick.choices !== choices) setPick(null)
  }, [pick, choices])
  // Both lists can show this group. Lock both copies through the refresh.
  const mutationKey = ['recording-group-sport', groupId]
  const pending = useIsMutating({ mutationKey }) > 0
  const mutation = useMutation({
    mutationKey,
    mutationFn: (answer: Answer) =>
      'sport' in answer ? setGroupSportType(groupId, answer.sport) : keepGroupSports(groupId, answer.choices),
    onSuccess: (_, answer) => {
      addToast({
        type: 'success',
        title: 'sport' in answer ? t('workshopOperations.recordingGroup.toasts.sportUpdated') : t('groupSport.kept'),
      })
    },
    onError: error => {
      const text = recordingGroupErrorText(
        error,
        t,
        { title: t('workshopOperations.recordingGroup.toasts.sportSaveFailed') },
        { title: t('groupMerge.busy') },
      )
      addToast({ type: 'error', ...text, duration: 0 })
    },
    onSettled: async (_, error) => {
      if (error instanceof ApiError && error.json?.code === 'fusion_busy') return
      if (!error || (error instanceof ApiError && (error.status === 404 || error.json?.code === 'groups_changed'))) {
        setPick(null)
      }
      invalidateAfterFusion(client, { recordingGroupId: groupId })
      invalidateAfterSportAnswer(client)
      // Join the visible reads already started by the invalidation helpers.
      await Promise.all(
        ['recording-groups', 'recording-group', 'fusion-queue'].map(key =>
          client.refetchQueries({ queryKey: [key], type: 'active' }, { cancelRefetch: false }),
        ),
      )
    },
  })

  // Disabling the focused button drops keyboard focus. A retry should be
  // one keystroke away. The list handles removal of the entire card.
  const saving = pending || mutation.isPending
  const [trigger, setTrigger] = useState<HTMLButtonElement | null>(null)
  useEffect(() => {
    if (saving || !trigger) return
    setTrigger(null)
    if (document.activeElement !== document.body) return
    if (trigger.isConnected) trigger.focus({ preventScroll: true })
  }, [saving, trigger])

  function editorUrl() {
    const params = new URLSearchParams({ group: groupId })
    if (selected) {
      params.set('sport_type', selected.sport_type)
      if (selected.sub_type) params.set('sub_type', selected.sub_type)
      params.set('is_electric', String(selected.is_electric))
      params.set('is_indoor', String(selected.is_indoor))
    }
    return `/fusion?${params}`
  }

  return {
    question,
    selected,
    editorUrl,
    saving,
    respond: (button: HTMLButtonElement, answer: Answer, onSuccess?: () => void) => {
      const focused = button === document.activeElement
      mutation.mutate(answer, { onSuccess, onSettled: () => focused && setTrigger(button) })
    },
    select: (sport: RecordingSport) => choices && setPick({ choices, key: sportKey(sport) }),
  }
}

type GroupSport = ReturnType<typeof useGroupSport>

const saveButton =
  'cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50'

function sportKey(sport: RecordingSport) {
  return JSON.stringify([sport.sport_type, sport.sub_type, sport.is_electric, sport.is_indoor])
}

export function GroupSportQuestion({ state, disabled }: { state: GroupSport; disabled?: boolean }) {
  const { question, selected, select, respond, saving } = state
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const name = useId()
  const hint = useId()
  const scope = useId()
  if (!question) return null
  const current = selected ?? question.suggested
  return (
    <fieldset
      disabled={disabled || saving}
      aria-describedby={hint}
      className="mb-4 min-w-0 border-b border-neutral-200 pb-4 text-sm dark:border-neutral-700"
    >
      <legend className="font-semibold">{t('groupSport.question')}</legend>
      <p id={hint} role="status" className="mt-1 text-neutral-600 dark:text-neutral-300">
        {selected ? t('groupSport.unsaved') : t('groupSport.suggested')}
      </p>
      <div className="my-3 flex flex-wrap gap-2">
        {question.choices.map(choice => {
          const key = sportKey(choice)
          const checked = key === sportKey(current)
          return (
            <label
              key={key}
              className={`flex min-w-0 cursor-pointer items-center gap-2 rounded-lg border px-3 py-2 wrap-anywhere focus-within:ring-2 focus-within:ring-accent-DEFAULT has-disabled:cursor-not-allowed has-disabled:opacity-60 ${checked ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 font-medium dark:bg-accent-DEFAULT/15' : 'border-neutral-300 dark:border-neutral-600'}`}
            >
              <input
                type="radio"
                name={name}
                checked={checked}
                className="shrink-0 accent-accent-DEFAULT"
                onChange={() => select(choice)}
                onClick={() => {
                  if (checked && !selected) select(choice)
                }}
              />
              {sportConflictTupleLabel(activitySportTuple(choice), language)}
            </label>
          )
        })}
      </div>
      <p id={scope} className="mb-3 text-neutral-600 dark:text-neutral-300">
        {t('groupSport.scope')}
      </p>
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          aria-describedby={scope}
          className={saveButton}
          onClick={event => respond(event.currentTarget, { sport: current })}
        >
          {t('groupSport.save')}
        </button>
        <button
          type="button"
          className={secondaryButton}
          onClick={event => respond(event.currentTarget, { choices: question.choices })}
        >
          {t('groupSport.keep')}
        </button>
      </div>
    </fieldset>
  )
}
