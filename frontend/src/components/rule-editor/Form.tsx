import { useEffect, useRef, useState } from 'react'
import { useCurrentUserId } from '@/providers/UserProvider'
import type { AutomationRule, RuleBranch, RuleConditionGroup, RuleAction } from '@/api/types'
import { useRuleTargetSchedules } from '@/lib/ruleSchedules'
import {
  currentLanguage,
  inputClass,
  actionAllowed,
  availableActions,
  actionLabelByValue,
  actionTypeLabel,
  TRIGGER_LABEL_KEYS,
} from './catalog'
import { parseBranches, serializeBranches, defaultGroup, isValidTagRecord } from './normalize'
import { ConditionGroupBlock } from './Conditions'
import { ActionParams } from './Actions'
import { HelpCircle } from 'lucide-react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGear } from '@/api/gear'
import { fetchTags } from '@/api/tags'
import { fetchDevices } from '@/api/hardware'
function HelpHint({ text }: { text: string }) {
  return (
    <span className="group relative inline-flex">
      <HelpCircle className="w-3.5 h-3.5 text-neutral-400 dark:text-neutral-500 cursor-help" aria-label={text} />
      <span
        role="tooltip"
        className="absolute left-1/2 top-full mt-3 z-50 -translate-x-1/2 w-64 rounded-md
                   bg-neutral-900 dark:bg-neutral-100 text-neutral-100 dark:text-neutral-900
                   text-xs leading-snug px-3 py-2 shadow-lg pointer-events-none normal-case
                   opacity-0 invisible group-hover:opacity-100 group-hover:visible
                   transition-[opacity,visibility] duration-100 delay-500"
      >
        {text}
      </span>
    </span>
  )
}

interface RuleEditorProps {
  rule?: AutomationRule | null
  /** Pre-fill values for new rules (e.g. from URL params) */
  initialData?: Partial<AutomationRule> | null
  onSave: (data: Partial<AutomationRule>) => void
  onCancel: () => void
  isSaving?: boolean
  conflict?: boolean
  onKeep?: () => void
  onReload?: () => void
}

export default function RuleEditor({
  rule,
  initialData,
  onSave,
  onCancel,
  isSaving,
  conflict,
  onKeep,
  onReload,
}: RuleEditorProps) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const seed = rule ?? initialData
  const [copyStatus, setCopyStatus] = useState<'copied' | 'copyFailed' | null>(null)
  const inactiveDraft = !rule && initialData?.is_active === false
  const nameInput = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (inactiveDraft) nameInput.current?.focus()
  }, [inactiveDraft])
  const [name, setName] = useState(seed?.name ?? '')
  const [priority, setPriority] = useState(seed?.priority ?? 0)
  const [triggerEvent, setTriggerEvent] = useState<
    'on_import' | 'on_enrichment_complete' | 'on_manual_apply' | 'on_gear_usage_update'
  >(seed?.trigger_event ?? 'on_import')
  const [stopOnMatch, setStopOnMatch] = useState(seed?.stop_on_match ?? false)

  const userId = useCurrentUserId()
  const [retroactive, setRetroactive] = useState(seed?.apply_retroactively ?? false)
  const [initialBranches] = useState(() => parseBranches(seed))
  const [branches, setBranches] = useState<RuleBranch[]>(initialBranches ?? [])
  const isGear = triggerEvent === 'on_gear_usage_update'
  const actionsLocked = seed?.is_system
  const allowBranches = !actionsLocked || seed?.system_type === 'commute_auto'
  const options = availableActions(triggerEvent)
  const [actionError, setActionError] = useState<string | null>(null)

  const { data: gearData } = useQuery({
    queryKey: ['gear-list', userId],
    queryFn: () => fetchGear(false),
  })
  const { data: tagList, isSuccess: tagsLoaded } = useQuery({
    queryKey: ['tags', userId],
    queryFn: fetchTags,
  })
  const { data: recorderList } = useQuery({
    queryKey: ['devices-recorders', userId],
    queryFn: () => fetchDevices('recorder'),
  })
  const { data: sensorList } = useQuery({
    queryKey: ['devices-sensors', userId],
    queryFn: () => fetchDevices('sensor'),
  })

  const { schedules: targetSchedules, unusable: unusableSchedules, loaded: schedulesLoaded } = useRuleTargetSchedules()

  const tags = (tagList ?? []).filter(isValidTagRecord)
  const recorders = recorderList ?? []
  const sensors = sensorList ?? []

  const gearList = (gearData ?? []).filter(g => !g.is_retired && g.status !== 'retired')
  const unreadable = branches.length === 0
  const actions = branches[0]?.actions ?? []
  const totalConditions = branches[0]?.condition_groups.reduce((s, g) => s + g.conditions.length, 0) ?? 0
  function addBranch(type: 'else_if' | 'else') {
    const branch: RuleBranch = {
      type,
      condition_groups: type === 'else' ? [] : [defaultGroup(triggerEvent)],
      actions: actionsLocked ? actions : [],
    }
    const i = branches.findIndex(b => b.type === 'else')
    setBranches(i < 0 ? [...branches, branch] : [...branches.slice(0, i), branch, ...branches.slice(i)])
  }
  function removeBranch(idx: number) {
    setBranches(prev => prev.filter((_, i) => i !== idx))
  }

  const renameOnly =
    rule &&
    name.trim() !== rule.name &&
    (unreadable ||
      (initialBranches === branches &&
        priority === rule.priority &&
        triggerEvent === rule.trigger_event &&
        stopOnMatch === rule.stop_on_match &&
        retroactive === rule.apply_retroactively))
  async function copyDraft() {
    try {
      const draft = {
        name,
        priority,
        trigger_event: triggerEvent,
        stop_on_match: stopOnMatch,
        apply_retroactively: retroactive,
        branches,
      }
      await navigator.clipboard.writeText(JSON.stringify(unreadable ? { name } : draft, null, 2))
      setCopyStatus('copied')
    } catch {
      setCopyStatus('copyFailed')
    }
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!name.trim() || isSaving) return
    setCopyStatus(null)
    setActionError(null)
    if (renameOnly) {
      onSave({ name: name.trim() })
      return
    }
    if (unreadable) return
    try {
      const content = serializeBranches(branches, triggerEvent, tags, t, language)
      onSave({
        ...content,
        ...(inactiveDraft && { is_active: false }),
        name: name.trim(),
        priority,
        trigger_event: triggerEvent,
        stop_on_match: stopOnMatch,
        apply_retroactively: retroactive,
      })
    } catch (error) {
      setActionError(error instanceof Error ? error.message : t('ruleEditor.errors.actionsConflict'))
    }
  }
  return (
    <form
      onSubmit={handleSubmit}
      onChange={() => {
        setActionError(null)
        setCopyStatus(null)
      }}
      className="space-y-6"
    >
      {/* Name & Priority */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
        <div className="sm:col-span-2">
          <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('ruleEditor.nameRequiredLabel')}
          </label>
          <input
            type="text"
            ref={nameInput}
            value={name}
            onChange={e => setName(e.target.value)}
            required
            className={inputClass + ' w-full'}
            placeholder={t('ruleEditor.namePlaceholder')}
          />
        </div>
        <div>
          <label className="flex items-center gap-1.5 text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('ruleEditor.priority')}
            <HelpHint text={t('ruleEditor.priorityHelp')} />
          </label>
          <input
            type="number"
            disabled={unreadable}
            value={priority}
            onChange={e => setPriority(Number(e.target.value))}
            min={seed?.is_system ? undefined : 0}
            required
            className={inputClass + ' w-full'}
          />
        </div>
      </div>

      {unreadable && (
        <div className="space-y-2 text-sm">
          <p role="alert" className="text-amber-700 dark:text-amber-300">
            {t('ruleEditor.unreadable')}
          </p>
          {!actionsLocked && (
            <button
              type="button"
              className="text-accent-DEFAULT hover:underline"
              onClick={() => setBranches([{ type: 'if', condition_groups: [defaultGroup(triggerEvent)], actions: [] }])}
            >
              {t('ruleEditor.rebuild')}
            </button>
          )}
        </div>
      )}
      {/* Trigger Event & Stop-on-Match */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('ruleEditor.trigger')}
          </label>
          <select
            disabled={unreadable}
            aria-label={t('ruleEditor.trigger')}
            value={triggerEvent}
            onChange={e => setTriggerEvent(e.target.value as typeof triggerEvent)}
            className={inputClass + ' w-full'}
          >
            {!Object.hasOwn(TRIGGER_LABEL_KEYS, triggerEvent) && (
              <option value={triggerEvent} disabled>
                {t('ruleEditor.unlisted', { value: triggerEvent })}
              </option>
            )}
            {Object.entries(TRIGGER_LABEL_KEYS).map(([value, key]) => (
              <option key={value} value={value}>
                {t(key)}
              </option>
            ))}
          </select>
        </div>
        <div className="flex items-end pb-1">
          <label className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300 cursor-pointer">
            <input
              type="checkbox"
              disabled={unreadable}
              checked={stopOnMatch}
              onChange={e => setStopOnMatch(e.target.checked)}
              className="rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
            />
            {t('ruleEditor.stopFurtherRules')}
          </label>
        </div>
      </div>

      {!isGear && (
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            className="accent-accent-DEFAULT"
            checked={retroactive}
            onChange={event => setRetroactive(event.target.checked)}
            disabled={actionsLocked || unreadable}
          />
          {t('ruleEditor.retroactive')}
        </label>
      )}
      {branches.map((branch, branchIdx) => {
        const { condition_groups: groups, actions } = branch
        const patch = (changes: Partial<RuleBranch>) =>
          setBranches(branches.map((b, i) => (i === branchIdx ? { ...branch, ...changes } : b)))
        const setGroups = (condition_groups: RuleConditionGroup[]) => patch({ condition_groups })
        const setActions = (actions: RuleAction[]) => patch({ actions })
        // Groups mutations
        function addGroup() {
          setGroups([...groups, defaultGroup(triggerEvent)])
        }
        function updateGroup(i: number, g: RuleConditionGroup) {
          setGroups(groups.map((old, idx) => (idx === i ? g : old)))
        }
        function removeGroup(i: number) {
          setGroups(groups.filter((_, idx) => idx !== i))
        }

        // Actions mutations
        function addAction() {
          setActions([...actions, { action: isGear ? 'notify' : 'add_tag', params: {} }])
        }
        function removeAction(idx: number) {
          setActions(actions.filter((_, i) => i !== idx))
        }
        function updateAction(idx: number, action: string, params: Record<string, any>) {
          setActions(actions.map((a, i) => (i === idx ? { action, params } : a)))
        }

        return (
          <section
            key={branchIdx}
            className={branchIdx ? 'border-l-2 border-neutral-300 dark:border-neutral-700 pl-4 space-y-3' : 'space-y-4'}
          >
            {branchIdx > 0 && (
              <div className="flex items-center gap-2">
                <span className="text-sm font-semibold text-neutral-600 dark:text-neutral-400 uppercase tracking-wide">
                  {branch.type === 'else' ? t('ruleEditor.branches.else') : t('ruleEditor.branches.elseIf')}
                </span>
                <button
                  type="button"
                  onClick={() => removeBranch(branchIdx)}
                  className="ml-auto text-xs text-rose-500 hover:text-rose-700 dark:hover:text-rose-400 cursor-pointer"
                >
                  {t('ruleEditor.branches.removeBranch')}
                </button>
              </div>
            )}
            {branch.type !== 'else' && (
              <div>
                <div className="flex items-center justify-between mb-3">
                  <div>
                    <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                      {t('ruleEditor.conditionsRequired')}
                    </h3>
                    {groups.length > 1 && (
                      <p className="text-xs text-neutral-400 mt-0.5">{t('ruleEditor.groupsAndHint')}</p>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={addGroup}
                    className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors cursor-pointer"
                  >
                    {t('ruleEditor.addGroup')}
                  </button>
                </div>
                {!groups.some(group => group.conditions.length) && (
                  <p className="text-sm text-neutral-400 py-2">{t('ruleEditor.minConditionRequired')}</p>
                )}
                <div className="space-y-3">
                  {groups.map((g, i) => (
                    <div key={i}>
                      {i > 0 && (
                        <div className="flex items-center gap-2 my-2">
                          <div className="flex-1 border-t border-dashed border-neutral-300 dark:border-neutral-700" />
                          <span className="text-xs font-semibold text-neutral-500 uppercase tracking-wide px-2">
                            {t('ruleEditor.logic.and')}
                          </span>
                          <div className="flex-1 border-t border-dashed border-neutral-300 dark:border-neutral-700" />
                        </div>
                      )}
                      <ConditionGroupBlock
                        trigger={triggerEvent}
                        group={g}
                        groupIndex={i}
                        totalGroups={groups.length}
                        onChange={updated => updateGroup(i, updated)}
                        onRemove={() => removeGroup(i)}
                        tags={tags}
                        tagsLoaded={tagsLoaded}
                        gearList={gearList ?? []}
                        recorders={recorders}
                        sensors={sensors}
                      />
                    </div>
                  ))}
                </div>
              </div>
            )}
            <fieldset disabled={actionsLocked}>
              {/* Actions */}
              <div>
                <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
                  {t('ruleEditor.actionsRequired')}
                </h3>
                <div className="border border-neutral-200 dark:border-neutral-700 rounded-lg p-3 space-y-2 bg-white dark:bg-neutral-900/30">
                  {actions.length === 0 && (
                    <p className="text-sm text-neutral-400 py-2">{t('ruleEditor.minActionRequired')}</p>
                  )}
                  <div className="space-y-2">
                    {actions.map((act, idx) => (
                      <div key={idx} className="flex items-start gap-2 flex-wrap">
                        <select
                          value={act.action}
                          onChange={e => updateAction(idx, e.target.value, {})}
                          className={inputClass}
                        >
                          {!actionAllowed(act.action, triggerEvent) && (
                            <option value={act.action} disabled>
                              {actionLabelByValue(act.action, t, language)}
                            </option>
                          )}
                          {options.map(a => (
                            <option key={a.value} value={a.value}>
                              {actionTypeLabel(a, t, language)}
                            </option>
                          ))}
                        </select>
                        {!actionAllowed(act.action, triggerEvent) && (
                          <p className="text-xs text-amber-700 dark:text-amber-300">{t('ruleEditor.incompatible')}</p>
                        )}
                        <ActionParams
                          action={act.action}
                          params={act.params}
                          gearList={gearList ?? []}
                          tags={tags}
                          tagsLoaded={tagsLoaded}
                          schedules={targetSchedules}
                          unusableSchedules={unusableSchedules}
                          schedulesLoaded={schedulesLoaded}
                          triggerEvent={triggerEvent}
                          onChange={params => updateAction(idx, act.action, params)}
                          t={t}
                          language={language}
                        />
                        <button
                          type="button"
                          onClick={() => removeAction(idx)}
                          className="text-neutral-400 hover:text-rose-500 transition-colors cursor-pointer"
                          title={t('ruleEditor.removeAction')}
                        >
                          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                            <path
                              fillRule="evenodd"
                              d="M4.293 4.293a1 1 0 011.414 0L10 8.586l4.293-4.293a1 1 0 111.414 1.414L11.414 10l4.293 4.293a1 1 0 01-1.414 1.414L10 11.414l-4.293 4.293a1 1 0 01-1.414-1.414L8.586 10 4.293 5.707a1 1 0 010-1.414z"
                              clipRule="evenodd"
                            />
                          </svg>
                        </button>
                      </div>
                    ))}
                  </div>
                  <button
                    type="button"
                    onClick={addAction}
                    className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors cursor-pointer"
                  >
                    {t('ruleEditor.addAction')}
                  </button>
                </div>
              </div>
            </fieldset>
          </section>
        )
      })}
      {!unreadable && allowBranches && (
        <div className="flex gap-2">
          <button
            type="button"
            onClick={() => addBranch('else_if')}
            className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors cursor-pointer"
          >
            {t('ruleEditor.addElseIf')}
          </button>
          {!branches.some(b => b.type === 'else') && (
            <button
              type="button"
              onClick={() => addBranch('else')}
              className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 text-accent-DEFAULT hover:bg-accent-DEFAULT/10 transition-colors cursor-pointer"
            >
              {t('ruleEditor.addElse')}
            </button>
          )}
        </div>
      )}

      {conflict && (
        <div className="space-y-2 rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200">
          <p role="alert">{t('ruleEditor.conflict.message')}</p>
          <div className="flex flex-wrap gap-4">
            <button type="button" className="cursor-pointer underline" disabled={isSaving} onClick={onKeep}>
              {t('ruleEditor.conflict.keep')}
            </button>
            <button type="button" className="cursor-pointer underline" disabled={isSaving} onClick={copyDraft}>
              {t('ruleEditor.conflict.copy')}
            </button>
            <button type="button" className="cursor-pointer underline" disabled={isSaving} onClick={onReload}>
              {t('ruleEditor.conflict.reload')}
            </button>
          </div>
          {copyStatus && <p role="status">{t(`ruleEditor.conflict.${copyStatus}`)}</p>}
        </div>
      )}

      {/* Submit */}
      <div className="flex flex-col items-end gap-1 pt-2">
        {!unreadable && !renameOnly && (!name.trim() || totalConditions === 0 || actions.length === 0) && (
          <p className="text-xs text-amber-600 dark:text-amber-400">
            {!name.trim()
              ? t('ruleEditor.nameRequired')
              : totalConditions === 0
                ? t('ruleEditor.minConditionRequired')
                : t('ruleEditor.minActionRequired')}
          </p>
        )}
        {actionError && (
          <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
            {actionError}
          </p>
        )}
        <div className="flex gap-3">
          <button
            type="button"
            onClick={onCancel}
            className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={isSaving || !name.trim() || (!renameOnly && (totalConditions === 0 || actions.length === 0))}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {isSaving ? t('ruleEditor.saving') : t('account.actions.save')}
          </button>
        </div>
      </div>
    </form>
  )
}
