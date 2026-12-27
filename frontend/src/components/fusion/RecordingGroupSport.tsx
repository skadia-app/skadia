import {
  createContext,
  type ReactNode,
  type Ref,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from 'react'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import {
  keepGroupSports,
  setGroupSportType,
  type RecordingGroupDetail,
  type RecordingSport,
  type RecordingSportQuestion,
} from '@/api/recordingGroups'
import { FALLBACK_LANGUAGE, isSupportedLanguage } from '@/i18n/languages'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import {
  activitySportTuple,
  completeSportTuple,
  sportConflictModifiers,
  sportConflictTupleLabel,
} from '@/lib/sportConflict'
import { invalidateAfterSportAnswer } from '@/lib/sportConflictInvalidation'
import { useToast } from '@/lib/toast'
import Toggle from '@/components/Toggle'
import { ModalShell } from '@/components/ui/ModalShell'
import {
  isSelectableSportTuple,
  normalizeSportTuple,
  selectableSportTupleOptions,
  type SportOption,
} from '@/lib/sportTaxonomy'
import { secondaryButton } from './RecordingCard'

type Answer = { sport: RecordingSport } | { choices: RecordingSport[] }

function useSportPicks() {
  const [picks, setPicks] = useState<Record<string, string | null>>({})
  const update = useCallback((id: string, pick: string | null) => {
    setPicks(previous => ({ ...previous, [id]: pick }))
  }, [])
  return { picks, update }
}

const PickContext = createContext<ReturnType<typeof useSportPicks> | null>(null)

/** Both lists share unsaved choices, scoped to this visit to the queue. */
export function GroupSportPicks({ children }: { children: ReactNode }) {
  const value = useSportPicks()
  return <PickContext.Provider value={value}>{children}</PickContext.Provider>
}

export function useGroupSport(groupId: string, question?: RecordingSportQuestion | null) {
  const client = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const local = useSportPicks()
  const { picks, update } = useContext(PickContext) ?? local
  // A refresh may add, drop or reorder options. The choice stands for as long
  // as the sport itself is still on offer.
  const selected = question?.choices.find(choice => sportKey(choice) === picks[groupId])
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
        update(groupId, null)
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
  // one keystroke away. If the question is gone, focus moves to a button that
  // stays. The list handles removal of the entire card.
  const saving = pending || mutation.isPending
  const [trigger, setTrigger] = useState<HTMLButtonElement | null>(null)
  const focusFallback = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (saving || !trigger) return
    setTrigger(null)
    if (document.activeElement !== document.body) return
    const target = trigger.isConnected ? trigger : focusFallback.current
    target?.focus({ preventScroll: true })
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
    focusFallback,
    respond: (button: HTMLButtonElement, answer: Answer, onSuccess?: () => void) => {
      const focused = button === document.activeElement
      mutation.mutate(answer, { onSuccess, onSettled: () => focused && setTrigger(button) })
    },
    select: (sport: RecordingSport) => update(groupId, sportKey(sport)),
  }
}

type GroupSport = ReturnType<typeof useGroupSport>

const saveButton =
  'cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50'

function sportKey(sport: RecordingSport) {
  return JSON.stringify([sport.sport_type, sport.sub_type, sport.is_electric, sport.is_indoor])
}

export function GroupSportQuestion({
  state,
  disabled,
  fieldsetRef,
}: {
  state: GroupSport
  disabled?: boolean
  fieldsetRef?: Ref<HTMLFieldSetElement>
}) {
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
      ref={fieldsetRef}
      tabIndex={-1}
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

function initialSport(group: RecordingGroupDetail) {
  const members = group.members.filter(m => m.sport_type !== 'multisport')
  const primary = members.find(m => m.activity_id === group.primary_activity_id) ?? members[0]
  if (!primary) return null
  const source = group.sport_type ? { ...group, sport_type: group.sport_type } : primary
  const normalized = normalizeSportTuple(source.sport_type, source.sub_type)
  return {
    ...activitySportTuple(source),
    sportType: normalized.sportType,
    subType: normalized.subType,
    isVirtual: false,
  }
}

export function GroupSportControls({
  group,
  state,
  disabled,
}: {
  group: RecordingGroupDetail
  state: GroupSport
  disabled: boolean
}) {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const [draft, setDraft] = useState<ReturnType<typeof initialSport>>(null)
  const title = useId()
  const scope = useId()
  const questionRef = useRef<HTMLFieldSetElement>(null)
  const { addToast } = useToast()
  // A background refresh can replace an open editor with a new question.
  useEffect(() => {
    if (!draft || !group.sport_question || state.saving) return
    setDraft(null)
    addToast({ type: 'info', title: t('groupSport.newQuestion') })
    questionRef.current?.focus()
  }, [draft, group.sport_question, state.saving, addToast, t])
  if (group.sport_question) return <GroupSportQuestion state={state} disabled={disabled} fieldsetRef={questionRef} />

  const initial = initialSport(group)
  if (!initial) return null

  const valid = draft && isSelectableSportTuple(draft.sportType, draft.subType) && draft.sportType !== 'unknown'
  const close = () => setDraft(null)
  const { saving, respond } = state
  function save(button: HTMLButtonElement) {
    if (!draft || !valid) return
    const sport = {
      sport_type: draft.sportType,
      sub_type: draft.subType || null,
      is_electric: draft.isElectric,
      is_indoor: draft.isIndoor,
    }
    respond(button, { sport }, close)
  }

  return (
    <div className="mb-5">
      <button
        ref={state.focusFallback}
        type="button"
        className={secondaryButton}
        disabled={disabled || saving}
        onClick={() => setDraft(initial)}
      >
        {t('groupSport.edit')}
      </button>
      {draft && (
        <ModalShell
          onClose={() => {
            if (!saving) close()
          }}
          ariaLabelledBy={title}
          ariaDescribedBy={scope}
          className="max-h-[92dvh] w-[calc(100%-1.5rem)] space-y-4 overflow-y-auto p-4 wrap-anywhere sm:p-6"
        >
          <h2 id={title} className="text-lg font-semibold">
            {t('groupSport.edit')}
          </h2>
          <p id={scope} className="text-sm text-neutral-700 dark:text-neutral-300">
            {t('groupSport.scope')}
          </p>
          <FusionSportSelect
            disabled={saving}
            sport={valid ? { value: draft.sportType, subType: draft.subType } : undefined}
            onChange={next => setDraft(completeSportTuple(next?.value ?? '', next?.subType))}
          />
          <div className="flex flex-wrap gap-4">
            {valid &&
              sportConflictModifiers(draft, language)
                .filter(({ field }) => field !== 'isVirtual')
                .map(({ field, label }) => (
                  <label key={field} className="flex items-center gap-2 text-sm">
                    <Toggle
                      checked={draft[field]}
                      onChange={checked => setDraft({ ...draft, [field]: checked })}
                      aria-label={label}
                      disabled={saving}
                    />
                    {label}
                  </label>
                ))}
          </div>
          <div className="flex flex-wrap justify-end gap-2">
            <button type="button" className={secondaryButton} disabled={saving} onClick={close}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className={saveButton}
              disabled={saving || !valid}
              onClick={event => save(event.currentTarget)}
            >
              {t('groupSport.save')}
            </button>
          </div>
        </ModalShell>
      )}
    </div>
  )
}

type Sport = Pick<SportOption, 'value' | 'subType'>

function optionKey(sport: Sport) {
  return `${sport.value}:${sport.subType ?? ''}`
}

/** A group sport and a fusion result both need a sport without legs. */
export function FusionSportSelect({
  sport,
  onChange,
  disabled,
}: {
  sport?: Sport
  onChange: (sport?: SportOption) => void
  disabled?: boolean
}) {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const options = useMemo(
    () => selectableSportTupleOptions(language).filter(option => option.value !== 'multisport'),
    [language],
  )
  return (
    <label className="flex flex-wrap items-center gap-2 text-sm">
      {t('sportFilter.sportType')}
      <select
        value={sport ? optionKey(sport) : ''}
        disabled={disabled}
        onChange={event => onChange(options.find(option => optionKey(option) === event.target.value))}
        className="min-w-0 max-w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        <option value="">{t('ruleEditor.actionParams.chooseSport')}</option>
        {options.map(option => (
          <option key={optionKey(option)} value={optionKey(option)}>
            {option.label}
          </option>
        ))}
      </select>
    </label>
  )
}
