import { HelpCircle } from 'lucide-react'
import type { AutomationRule, RuleBranch, RuleConditionGroup, RuleAction } from '@/api/types'
import { useTranslation } from 'react-i18next'
import { currentLanguage, ACTION_TYPES, actionTypeLabel, inputClass } from './catalog'
import { useState } from 'react'
import {
  defaultGroup,
  normaliseGroups,
  flattenGroups,
  validateConditionGroupsForSubmit,
  SET_FIELD_ACTION_TO_FIELD,
  MODIFIER_ACTION_SPECS,
  denormaliseActions,
  dedupeSystemTagActions,
  validateRuleActionsForSubmit,
} from './normalize'
import { useQuery } from '@tanstack/react-query'
import { fetchGear } from '@/api/gear'
import { fetchTags } from '@/api/tags'
import { fetchDevices } from '@/api/hardware'
import { useRuleTargetSchedules } from '@/lib/ruleSchedules'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { ruleModifierControlsForTuple } from '@/lib/ruleSportProjection'
import {
  type RuleTupleModifierKey,
  ACTION_MODIFIER_PARAM_BY_KEY,
  tupleDefaultModifier,
  findDuplicateSportTupleGroup,
  normaliseSportTupleConditionGroup,
} from './sport'
import { ConditionGroupBlock } from './Conditions'
import { ActionParams } from './Actions'

// ---------------------------------------------------------------------------
// Small UI bits
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Main RuleEditor component
// ---------------------------------------------------------------------------

interface RuleEditorProps {
  rule?: AutomationRule | null
  /** Pre-fill values for new rules (e.g. from URL params) */
  initialData?: Partial<AutomationRule> | null
  onSave: (data: Partial<AutomationRule>) => void
  onCancel: () => void
  isSaving?: boolean
}

export default function RuleEditor({ rule, initialData, onSave, onCancel, isSaving }: RuleEditorProps) {
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const seed = rule ?? initialData
  const [name, setName] = useState(seed?.name ?? '')
  const [priority, setPriority] = useState(seed?.priority ?? 0)
  const [triggerEvent, setTriggerEvent] = useState<
    'on_import' | 'on_enrichment_complete' | 'on_manual_apply' | 'on_gear_usage_update'
  >(seed?.trigger_event ?? 'on_import')
  const [stopOnMatch, setStopOnMatch] = useState(seed?.stop_on_match ?? false)
  // When a rule uses branches, the 'if' branch becomes the main conditions/actions,
  // and only 'else_if'/'else' branches are shown as SONST WENN/SONST blocks.
  const parsedBranches: RuleBranch[] = (() => {
    const raw = seed?.branches
    if (!raw) return []
    if (typeof raw === 'string') {
      try {
        return JSON.parse(raw)
      } catch {
        return []
      }
    }
    return raw as RuleBranch[]
  })()
  const ifBranch = parsedBranches.find(b => b.type === 'if')
  const elseIfBranches = parsedBranches.filter(b => b.type !== 'if')

  const [groups, setGroups] = useState<RuleConditionGroup[]>(() =>
    ifBranch ? ifBranch.condition_groups : normaliseGroups(seed as AutomationRule | null),
  )
  const [actions, setActions] = useState<RuleAction[]>(() =>
    ifBranch ? denormaliseActions(ifBranch.actions) : denormaliseActions(seed?.actions ?? []),
  )
  const [branches, setBranches] = useState<RuleBranch[]>(elseIfBranches)
  const [actionError, setActionError] = useState<string | null>(null)

  const { data: gearList } = useQuery({
    queryKey: ['gear-list'],
    queryFn: () => fetchGear(false),
  })
  const { data: tagList } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
  })
  const { data: recorderList } = useQuery({
    queryKey: ['devices-recorders'],
    queryFn: () => fetchDevices('recorder'),
  })
  const { data: sensorList } = useQuery({
    queryKey: ['devices-sensors'],
    queryFn: () => fetchDevices('sensor'),
  })

  const { schedules: targetSchedules, unusable: unusableSchedules, loaded: schedulesLoaded } = useRuleTargetSchedules()

  const tags = (tagList ?? []).map(t => ({ id: t.id, name: t.name, color: t.color }))
  const recorders = recorderList ?? []
  const sensors = sensorList ?? []

  // Groups mutations
  function addGroup() {
    setGroups([...groups, defaultGroup()])
  }
  function updateGroup(i: number, g: RuleConditionGroup) {
    setGroups(groups.map((old, idx) => (idx === i ? g : old)))
  }
  function removeGroup(i: number) {
    setGroups(groups.filter((_, idx) => idx !== i))
  }

  // Actions mutations
  function addAction() {
    setActions([...actions, { action: 'add_tag', params: {} }])
  }
  function removeAction(idx: number) {
    setActions(actions.filter((_, i) => i !== idx))
  }
  function updateAction(idx: number, action: string, params: Record<string, any>) {
    setActions(actions.map((a, i) => (i === idx ? { action, params } : a)))
  }

  // Branch mutations
  function addBranch(type: 'else_if' | 'else') {
    setBranches(prev => [...prev, { type, condition_groups: [], actions: [] }])
  }
  function removeBranch(idx: number) {
    setBranches(prev => prev.filter((_, i) => i !== idx))
  }
  function addBranchAction(branchIdx: number) {
    setBranches(prev =>
      prev.map((b, i) => (i === branchIdx ? { ...b, actions: [...b.actions, { action: 'add_tag', params: {} }] } : b)),
    )
  }
  function removeBranchAction(branchIdx: number, actionIdx: number) {
    setBranches(prev =>
      prev.map((b, i) => (i === branchIdx ? { ...b, actions: b.actions.filter((_, ai) => ai !== actionIdx) } : b)),
    )
  }
  function updateBranchAction(branchIdx: number, actionIdx: number, action: string, params: Record<string, any>) {
    setBranches(prev =>
      prev.map((b, i) =>
        i === branchIdx
          ? {
              ...b,
              actions: b.actions.map((a, ai) => (ai === actionIdx ? { action, params } : a)),
            }
          : b,
      ),
    )
  }
  function addBranchGroup(branchIdx: number) {
    setBranches(prev =>
      prev.map((b, i) => (i === branchIdx ? { ...b, condition_groups: [...b.condition_groups, defaultGroup()] } : b)),
    )
  }
  function updateBranchGroup(branchIdx: number, groupIdx: number, g: RuleConditionGroup) {
    setBranches(prev =>
      prev.map((b, i) =>
        i === branchIdx
          ? {
              ...b,
              condition_groups: b.condition_groups.map((old, gi) => (gi === groupIdx ? g : old)),
            }
          : b,
      ),
    )
  }
  function removeBranchGroup(branchIdx: number, groupIdx: number) {
    setBranches(prev =>
      prev.map((b, i) =>
        i === branchIdx
          ? {
              ...b,
              condition_groups: b.condition_groups.filter((_, gi) => gi !== groupIdx),
            }
          : b,
      ),
    )
  }

  const totalConditions = groups.reduce((s, g) => s + g.conditions.length, 0)

  /** Before saving, translate frontend action types back to canonical JSON. */
  function normaliseActions(raw: RuleAction[]): RuleAction[] {
    const tagNameByID = new Map(tags.map(tag => [tag.id, tag.name]))
    function tagNameForAction(a: RuleAction): string | undefined {
      const tagID = a.params?.tag_id
      if (!tagID) return undefined
      const explicit = tagNameByID.get(String(tagID))
      if (explicit) return explicit
      const lowered = String(tagID).toLowerCase()
      if (lowered.includes('ebike') || lowered.includes('e-bike')) return 'E-Bike'
      if (lowered.includes('indoor')) return 'Indoor'
      if (lowered.includes('virtual') || lowered.includes('virtuell')) return 'virtuell'
      if (lowered.includes('commute') || lowered.includes('pendel')) return 'Pendeln'
      return undefined
    }
    const normalized: RuleAction[] = []
    for (const a of raw) {
      const fieldName = SET_FIELD_ACTION_TO_FIELD[a.action]
      if (fieldName) {
        normalized.push({ action: 'set_field', params: { field: fieldName, value: a.params.value ?? false } })
        continue
      }
      if (a.action === 'set_sport_type') {
        const tuple = normalizeSportTuple(
          String(a.params?.sport_type ?? ''),
          a.params?.sub_type == null ? null : String(a.params.sub_type),
        )
        const subType = tuple.subType && tuple.subType !== 'generic' ? tuple.subType : ''
        normalized.push({
          action: 'set_sport_type',
          params: {
            sport_type: tuple.sportType,
            sub_type: subType,
          },
        })
        const controls = ruleModifierControlsForTuple(tuple.sportType, subType)
        for (const control of controls) {
          if (!control.actionApplicable) continue
          const key = control.key as RuleTupleModifierKey
          const paramKey = ACTION_MODIFIER_PARAM_BY_KEY[key]
          const value = a.params?.[paramKey] ?? tupleDefaultModifier(tuple.sportType, subType, key)
          if (value === undefined) continue
          normalized.push({
            action: MODIFIER_ACTION_SPECS.find(spec => spec.param === paramKey)!.action,
            params: { [paramKey]: value === true },
          })
        }
        continue
      }
      if (a.action === 'webhook' && a.params && 'allowlist' in a.params) {
        const { allowlist: _legacyAllowlist, ...params } = a.params
        normalized.push({ ...a, params })
        continue
      }
      normalized.push(a)
    }
    return dedupeSystemTagActions(normalized, tagNameForAction, t)
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!name.trim() || totalConditions === 0 || actions.length === 0) return
    setActionError(null)
    let normalizedActions: RuleAction[]
    let normalizedBranches: RuleBranch[] | null
    try {
      validateRuleActionsForSubmit(actions, t, language)
      normalizedActions = normaliseActions(actions)
      const normalizedGroups = groups.map(normaliseSportTupleConditionGroup)
      validateConditionGroupsForSubmit(normalizedGroups, t)
      let elseIfNumber = 0
      for (const b of branches) {
        if (b.type === 'else_if') elseIfNumber++
        validateConditionGroupsForSubmit(
          b.condition_groups.map(normaliseSportTupleConditionGroup),
          t,
          b.type === 'else_if' ? elseIfNumber : undefined,
        )
      }
      const duplicateGroup = findDuplicateSportTupleGroup(normalizedGroups)
      if (duplicateGroup !== null) {
        throw new Error(t('ruleEditor.validation.duplicateSportSelection', { index: duplicateGroup + 1 }))
      }
      normalizedBranches =
        branches.length > 0
          ? [
              { type: 'if' as const, condition_groups: normalizedGroups, actions: normalizedActions },
              ...branches.map(b => ({
                ...b,
                condition_groups: b.condition_groups.map(normaliseSportTupleConditionGroup),
                actions: (() => {
                  validateRuleActionsForSubmit(b.actions, t, language, t('ruleEditor.validation.branchActionSurface'))
                  return normaliseActions(b.actions)
                })(),
              })),
            ]
          : null
      const flat = flattenGroups(normalizedGroups)
      onSave({
        name: name.trim(),
        priority,
        trigger_event: triggerEvent,
        stop_on_match: stopOnMatch,
        condition_groups: normalizedGroups,
        // Also send flat for backward compatibility:
        conditions: flat.conditions,
        conditions_logic: flat.conditions_logic,
        actions: normalizedActions,
        // When branches exist, reconstruct: main groups/actions become the 'if' branch
        branches: normalizedBranches,
      })
    } catch (err) {
      setActionError(err instanceof Error ? err.message : t('ruleEditor.errors.actionsConflict'))
      return
    }
  }

  return (
    <form onSubmit={handleSubmit} className="space-y-6">
      {/* Name & Priority */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
        <div className="sm:col-span-2">
          <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('ruleEditor.nameRequiredLabel')}
          </label>
          <input
            type="text"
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
            value={priority}
            onChange={e => setPriority(Number(e.target.value))}
            min={0}
            className={inputClass + ' w-full'}
          />
        </div>
      </div>

      {/* Trigger Event & Stop-on-Match */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('ruleEditor.trigger')}
          </label>
          <select
            value={triggerEvent}
            onChange={e => setTriggerEvent(e.target.value as typeof triggerEvent)}
            className={inputClass + ' w-full'}
          >
            <option value="on_import">{t('ruleEditor.triggers.onImport')}</option>
            <option value="on_enrichment_complete">{t('ruleEditor.triggers.onEnrichmentComplete')}</option>
            <option value="on_manual_apply">{t('ruleEditor.triggers.onManualApply')}</option>
            <option value="on_gear_usage_update">{t('ruleEditor.triggers.onGearUsageUpdate')}</option>
          </select>
        </div>
        <div className="flex items-end pb-1">
          <label className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300 cursor-pointer">
            <input
              type="checkbox"
              checked={stopOnMatch}
              onChange={e => setStopOnMatch(e.target.checked)}
              className="rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
            />
            {t('ruleEditor.stopFurtherRules')}
          </label>
        </div>
      </div>

      {/* Condition groups */}
      <div>
        <div className="flex items-center justify-between mb-3">
          <div>
            <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('ruleEditor.conditionsRequired')}
            </h3>
            {groups.length > 1 && <p className="text-xs text-neutral-400 mt-0.5">{t('ruleEditor.groupsAndHint')}</p>}
          </div>
          <button
            type="button"
            onClick={addGroup}
            className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
          >
            {t('ruleEditor.addGroup')}
          </button>
        </div>
        {totalConditions === 0 && (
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
                group={g}
                groupIndex={i}
                totalGroups={groups.length}
                onChange={updated => updateGroup(i, updated)}
                onRemove={() => removeGroup(i)}
                tags={tags}
                gearList={gearList ?? []}
                recorders={recorders}
                sensors={sensors}
              />
            </div>
          ))}
        </div>
      </div>

      {/* Actions */}
      <div>
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          {t('ruleEditor.actionsRequired')}
        </h3>
        <div className="border border-neutral-200 dark:border-neutral-700 rounded-lg p-3 space-y-2 bg-white dark:bg-neutral-900/30">
          {actions.length === 0 && <p className="text-sm text-neutral-400 py-2">{t('ruleEditor.minActionRequired')}</p>}
          <div className="space-y-2">
            {actions.map((act, idx) => (
              <div key={idx} className="flex items-center gap-2">
                <select value={act.action} onChange={e => updateAction(idx, e.target.value, {})} className={inputClass}>
                  {ACTION_TYPES.map(a => (
                    <option key={a.value} value={a.value}>
                      {actionTypeLabel(a, t, language)}
                    </option>
                  ))}
                </select>
                <ActionParams
                  action={act.action}
                  params={act.params}
                  gearList={gearList ?? []}
                  tags={tags}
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
            className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
          >
            {t('ruleEditor.addAction')}
          </button>
        </div>
      </div>

      {/* Branches (ELSE-IF / ELSE) */}
      {branches.map((branch, branchIdx) => (
        <div key={branchIdx} className="rounded-lg border border-neutral-200 dark:border-neutral-700 p-4 space-y-3">
          {/* Branch header */}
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

          {/* Conditions for else_if branches */}
          {branch.type === 'else_if' && (
            <div className="space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('ruleEditor.conditions')}
                </span>
                <button
                  type="button"
                  onClick={() => addBranchGroup(branchIdx)}
                  className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
                >
                  {t('ruleEditor.addGroup')}
                </button>
              </div>
              {branch.condition_groups.length === 0 && (
                <p className="text-xs text-neutral-400 italic">{t('ruleEditor.noBranchConditions')}</p>
              )}
              <div className="space-y-2">
                {branch.condition_groups.map((g, gi) => (
                  <div key={gi}>
                    {gi > 0 && (
                      <div className="flex items-center gap-2 my-1">
                        <div className="flex-1 border-t border-dashed border-neutral-300 dark:border-neutral-700" />
                        <span className="text-xs font-semibold text-neutral-500 uppercase tracking-wide px-2">
                          {t('ruleEditor.logic.and')}
                        </span>
                        <div className="flex-1 border-t border-dashed border-neutral-300 dark:border-neutral-700" />
                      </div>
                    )}
                    <ConditionGroupBlock
                      group={g}
                      groupIndex={gi}
                      totalGroups={branch.condition_groups.length}
                      onChange={updated => updateBranchGroup(branchIdx, gi, updated)}
                      onRemove={() => removeBranchGroup(branchIdx, gi)}
                      tags={tags}
                      gearList={gearList ?? []}
                      recorders={recorders}
                      sensors={sensors}
                    />
                  </div>
                ))}
              </div>
            </div>
          )}

          {/* Actions for this branch */}
          <div className="space-y-2">
            <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
              {t('ruleEditor.branches.then')}
            </span>
            {branch.actions.length === 0 && (
              <p className="text-xs text-neutral-400 italic">{t('ruleEditor.noActions')}</p>
            )}
            <div className="space-y-2">
              {branch.actions.map((act, actionIdx) => (
                <div key={actionIdx} className="flex items-center gap-2">
                  <select
                    value={act.action}
                    onChange={e => updateBranchAction(branchIdx, actionIdx, e.target.value, {})}
                    className={inputClass}
                  >
                    {ACTION_TYPES.map(a => (
                      <option key={a.value} value={a.value}>
                        {actionTypeLabel(a, t, language)}
                      </option>
                    ))}
                  </select>
                  <ActionParams
                    action={act.action}
                    params={act.params}
                    gearList={gearList ?? []}
                    tags={tags}
                    schedules={targetSchedules}
                    unusableSchedules={unusableSchedules}
                    schedulesLoaded={schedulesLoaded}
                    triggerEvent={triggerEvent}
                    onChange={params => updateBranchAction(branchIdx, actionIdx, act.action, params)}
                    t={t}
                    language={language}
                  />
                  <button
                    type="button"
                    onClick={() => removeBranchAction(branchIdx, actionIdx)}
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
              onClick={() => addBranchAction(branchIdx)}
              className="mt-1 text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
            >
              {t('ruleEditor.addAction')}
            </button>
          </div>
        </div>
      ))}

      {/* Add-branch buttons */}
      <div className="flex gap-2">
        <button
          type="button"
          onClick={() => addBranch('else_if')}
          className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
        >
          {t('ruleEditor.addElseIf')}
        </button>
        {!branches.some(b => b.type === 'else') && (
          <button
            type="button"
            onClick={() => addBranch('else')}
            className="text-xs font-medium px-2.5 py-1 rounded border border-accent-DEFAULT/50 dark:border-orange-400/50 text-accent-600 dark:text-orange-400 hover:bg-accent-DEFAULT/10 dark:hover:bg-orange-400/10 transition-colors cursor-pointer"
          >
            {t('ruleEditor.addElse')}
          </button>
        )}
      </div>

      {/* Submit */}
      <div className="flex flex-col items-end gap-1 pt-2">
        {(!name.trim() || totalConditions === 0 || actions.length === 0) && (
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
            disabled={isSaving || !name.trim() || totalConditions === 0 || actions.length === 0}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {isSaving ? t('ruleEditor.saving') : t('account.actions.save')}
          </button>
        </div>
      </div>
    </form>
  )
}
