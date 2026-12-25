import { useState } from 'react'
import { Copy } from 'lucide-react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { fetchRules, createRule, updateRule, deleteRule } from '@/api/rules'
import { fetchTags } from '@/api/tags'
import type { UserTaskSchedule } from '@/api/tasks'
import type { AutomationRule } from '@/api/types'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useRuleTargetSchedules } from '@/lib/ruleSchedules'
import { displayAutomationRuleName } from '@/lib/i18nDisplay'
import { TRIGGER_LABEL_KEYS } from '@/components/rule-editor/catalog'
import { RulePreview, reasonLabel } from '@/components/rule-editor/Preview'
import { RuleSummary } from '@/components/rule-editor/Summary'
import type { ApplyResult } from '@/api/rules'
import { ApiError } from '@/api/client'
import RuleEditor from '@/components/RuleEditor'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { fmtDateNumeric, fmtDateTimeMedium } from '@/lib/format'
const READONLY_SYNC_SYSTEM_TYPES = ['electric_sync', 'virtual_sync', 'indoor_sync'] as const

function isReadonlySyncRule(rule: AutomationRule): boolean {
  return Boolean(
    rule.is_system &&
      rule.system_type &&
      READONLY_SYNC_SYSTEM_TYPES.includes(rule.system_type as (typeof READONLY_SYNC_SYSTEM_TYPES)[number]),
  )
}

function isRuleConflict(error: unknown) {
  return error instanceof ApiError && (error.status === 412 || error.status === 409)
}

export default function AutomationRulesPage() {
  const userId = useCurrentUserId()
  return <UserRules key={userId} userId={userId} />
}

function UserRules({ userId }: { userId: string }) {
  const { t } = useTranslation()
  const [preview, setPreview] = useState<string | null>(null)
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  // URL params: ?new=1&tag_name=foo or ?new=1&tag_id=uuid
  const urlNew = searchParams.get('new') === '1'
  const urlTagName = searchParams.get('tag_name')
  const urlTagId = searchParams.get('tag_id')

  const { addToast } = useToast()

  const [creating, setCreating] = useState<'new' | Partial<AutomationRule> | null>(urlNew ? 'new' : null)
  // The draft and its revision must survive list refreshes, including changes to search matches.
  const [editing, setEditing] = useState<AutomationRule | null>(null)
  const [applyResult, setApplyResult] = useState<ApplyResult | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  const [showReadonlySyncRules, setShowReadonlySyncRules] = useState(false)
  const [search, setSearch] = useState('')
  const {
    data: rules,
    isLoading,
    refetch,
  } = useQuery({
    queryKey: ['automation-rules', userId],
    queryFn: fetchRules,
  })

  const { schedules: targetSchedules, loaded: schedulesLoaded } = useRuleTargetSchedules()
  const { data: allTags } = useQuery({
    queryKey: ['tags', userId],
    queryFn: fetchTags,
  })

  // Build initial rule data from URL params
  const initialRuleData: Partial<AutomationRule> | undefined =
    urlNew && (urlTagName || urlTagId)
      ? {
          name: urlTagName ? `${t('automationRules.summary.actions.add_tag')} "${urlTagName}"` : '',
          actions: [
            {
              action: 'add_tag',
              params: { tag_id: urlTagId ?? allTags?.find(tag => tag.name === urlTagName)?.id ?? '' },
            },
          ],
        }
      : undefined

  function duplicateRule(rule: AutomationRule) {
    setCreating({
      name: t('automationRules.duplicateName', { name: rule.name }),
      is_active: false,
      priority: Math.max(0, rule.priority),
      trigger_event: rule.trigger_event,
      stop_on_match: rule.stop_on_match,
      apply_retroactively: rule.apply_retroactively,
      conditions: rule.conditions,
      conditions_logic: rule.conditions_logic,
      condition_groups: rule.condition_groups,
      branches: rule.branches,
      actions: rule.actions,
    })
  }

  function clearUrlParams() {
    if (urlNew || urlTagName || urlTagId) {
      setSearchParams({}, { replace: true })
    }
  }

  function showSaveError(err: unknown) {
    addToast({
      type: 'error',
      title: t('automationRules.toasts.saveFailed'),
      message: ruleSaveErrorMessage(err, t),
      duration: 0,
    })
  }

  const createMutation = useMutation({
    mutationFn: (data: Partial<AutomationRule>) => createRule(data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
      setCreating(null)
      clearUrlParams()
    },
    onError: showSaveError,
  })

  const updateMutation = useMutation({
    mutationFn: ({ base, data }: { base: AutomationRule; data: Partial<AutomationRule> }) =>
      updateRule(base.id, { ...data, version: base.version }),
    onSuccess: (_, { base }) => {
      queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
      setEditing(current => (current === base ? null : current))
    },
    onError: error => {
      if (!isRuleConflict(error)) showSaveError(error)
    },
  })

  const reloadMutation = useMutation({
    mutationFn: async (base: AutomationRule) => {
      const result = await refetch({ throwOnError: true })
      const latest = result.data?.find(rule => rule.id === base.id)
      if (!latest || latest.version <= base.version) throw new Error('No newer rule revision')
      return latest
    },
    onSuccess: (latest, base) => {
      setEditing(current => (current === base ? { ...latest } : current))
    },
    onError: () => addToast({ type: 'error', title: t('ruleEditor.conflict.reloadFailed'), duration: 0 }),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteRule(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
      setDeleteConfirmId(null)
    },
    onError: (err: unknown) => {
      // Prefer RFC7807 `detail` field over the raw body string so the user sees
      // the human-readable message rather than the full JSON envelope.
      const msg =
        err instanceof ApiError
          ? typeof err.json?.detail === 'string'
            ? err.json.detail
            : err.body
          : err instanceof Error
            ? err.message
            : t('tagsPage.unknownError')
      addToast({ type: 'error', title: t('automationRules.toasts.deleteFailed'), message: msg, duration: 0 })
    },
  })

  const toggleMutation = useMutation({
    mutationFn: ({ rule, active }: { rule: AutomationRule; active: boolean }) =>
      updateRule(rule.id, { is_active: active, version: rule.version }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
    },
    onError: error => {
      if (!isRuleConflict(error)) return showSaveError(error)
      queryClient.invalidateQueries({ queryKey: ['automation-rules', userId] })
      addToast({ type: 'warning', title: t('ruleEditor.conflict.toggle'), duration: 0 })
    },
  })

  function renderRule(rule: AutomationRule) {
    if (editing && editing.id === rule.id) {
      return (
        <div key={rule.id} className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
            {t('automationRules.editRule')}
          </h2>
          <RuleEditor
            key={editing.version}
            rule={editing}
            onSave={data => updateMutation.mutate({ base: editing, data })}
            onCancel={() => setEditing(null)}
            isSaving={updateMutation.isPending || reloadMutation.isPending}
            conflict={updateMutation.variables?.base === editing && isRuleConflict(updateMutation.error)}
            onKeep={updateMutation.reset}
            onReload={() => reloadMutation.mutate(editing)}
          />
        </div>
      )
    }
    return (
      <RuleCard
        key={rule.id}
        rule={rule}
        tags={allTags}
        schedules={schedulesLoaded ? targetSchedules : undefined}
        onEdit={() => {
          updateMutation.reset()
          // A late response from an earlier edit of this same rule must not close this draft.
          setEditing({ ...rule })
        }}
        onToggle={active => toggleMutation.mutate({ rule, active })}
        onDelete={() => setDeleteConfirmId(rule.id)}
        onPreview={() => setPreview(rule.id)}
        onDuplicate={creating ? undefined : () => duplicateRule(rule)}
      />
    )
  }

  const visibleRules = (rules ?? []).filter(r => {
    if (r.id === editing?.id) return true
    if (!showReadonlySyncRules && isReadonlySyncRule(r)) {
      return false
    }
    if (search) {
      const q = search.toLowerCase()
      if (r.name.toLowerCase().includes(q)) return true
      const raw =
        JSON.stringify(r.conditions) +
        JSON.stringify(r.condition_groups) +
        JSON.stringify([r.actions, r.branches], (key, value) => (key === 'url' ? undefined : value))
      return raw.toLowerCase().includes(q)
    }
    return true
  })

  if (editing && !visibleRules.some(rule => rule.id === editing.id)) visibleRules.push(editing)

  const systemRules = visibleRules.filter(r => r.is_system)
  const userRules = visibleRules.filter(r => !r.is_system)
  const sortedSystemRules = [
    ...systemRules.filter(isReadonlySyncRule),
    ...systemRules.filter(rule => !isReadonlySyncRule(rule)),
  ]

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('automationRules.loading')}</div>
  }

  return (
    <div className="space-y-6">
      <Link
        to={urlTagName || urlTagId ? '/workshop/tags' : '/workshop'}
        className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
      >
        <span>&#8592;</span> {urlTagName || urlTagId ? t('automationRules.backToTags') : t('navigation.workshop')}
      </Link>

      <div className="flex flex-wrap gap-3 items-center justify-between">
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('automationRules.title')}</h1>
        <div className="flex flex-wrap items-center gap-3">
          <label className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400 cursor-pointer select-none">
            <input
              type="checkbox"
              checked={showReadonlySyncRules}
              onChange={e => setShowReadonlySyncRules(e.target.checked)}
              className="rounded"
            />
            {t('automationRules.showSyncRules')}
          </label>
          <button
            onClick={() => setPreview('preview')}
            className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 border border-neutral-300 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            {t('automationRules.actions.preview')}
          </button>
          <button
            onClick={() => setPreview('all')}
            className="px-4 py-2 rounded-lg text-sm font-medium text-accent-DEFAULT border border-accent-DEFAULT hover:bg-accent-DEFAULT/10 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            {t('automationRules.actions.applyRules')}
          </button>
          <button
            disabled={!!creating}
            onClick={() => setCreating('new')}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            {t('automationRules.actions.createRule')}
          </button>
        </div>
      </div>

      {applyResult && (
        <div className="rounded-lg border border-emerald-300 dark:border-emerald-700 bg-emerald-50 dark:bg-emerald-900/20 px-4 py-3 text-sm">
          <span className="text-emerald-700 dark:text-emerald-400">
            {applyResult.job_id
              ? t('automationRules.results.started')
              : applyResult.applied != null
                ? t('automationRules.results.applied', { count: applyResult.applied })
                : t('automationRules.results.completed')}
          </span>
        </div>
      )}

      {/* Search */}
      <input
        type="text"
        placeholder={t('automationRules.searchPlaceholder')}
        value={search}
        onChange={e => setSearch(e.target.value)}
        className="w-full border border-neutral-200 dark:border-neutral-700 rounded-lg px-3 py-2 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 placeholder:text-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT"
      />

      {/* Create form */}
      {creating && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
            {t(creating === 'new' ? 'automationRules.newRule' : 'automationRules.inactiveCopy')}
          </h2>
          <RuleEditor
            initialData={creating === 'new' ? initialRuleData : creating}
            onSave={data => createMutation.mutate(data)}
            onCancel={() => {
              setCreating(null)
              clearUrlParams()
            }}
            isSaving={createMutation.isPending}
          />
        </div>
      )}

      {/* System rules section */}
      {systemRules.length > 0 && (
        <div className="mb-6">
          <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400 mb-2">
            {t('automationRules.systemRules')}
          </h3>
          <div className="space-y-3">{sortedSystemRules.map(renderRule)}</div>
        </div>
      )}

      {/* User rules section */}
      {userRules.length > 0 ? (
        <div>
          {systemRules.length > 0 && (
            <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400 mb-2">
              {t('automationRules.myRules')}
            </h3>
          )}
          <div className="space-y-3">{userRules.map(renderRule)}</div>
        </div>
      ) : (
        !creating &&
        systemRules.length === 0 && (
          <div className="text-center py-16 text-neutral-400">{t('automationRules.empty')}</div>
        )
      )}

      {preview && (
        <RulePreview
          key={userId}
          selected={preview}
          rules={rules ?? []}
          onClose={() => setPreview(null)}
          onApplied={result => {
            setApplyResult(result)
            setTimeout(() => setApplyResult(null), 5000)
          }}
        />
      )}
      {/* Delete confirmation dialog */}
      {deleteConfirmId !== null &&
        (() => {
          const ruleToDelete = rules?.find(r => r.id === deleteConfirmId)
          if (!ruleToDelete) return null
          return (
            <div
              className="fixed inset-0 z-50 flex items-center justify-center bg-black/50"
              onClick={() => setDeleteConfirmId(null)}
            >
              <div
                className="bg-white dark:bg-neutral-900 rounded-xl border border-neutral-200 dark:border-neutral-700 p-6 shadow-xl max-w-sm w-full mx-4 space-y-4"
                onClick={e => e.stopPropagation()}
              >
                <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
                  {t('automationRules.deleteDialog.title')}
                </h3>
                <p className="text-sm text-neutral-600 dark:text-neutral-400">
                  {t('automationRules.deleteDialog.confirmPrefix')}{' '}
                  <span className="font-semibold text-neutral-900 dark:text-neutral-100">
                    "{displayAutomationRuleName(ruleToDelete, t)}"
                  </span>{' '}
                  {t('automationRules.deleteDialog.confirmSuffix')}
                </p>
                <div className="flex items-center justify-end gap-3">
                  <button
                    onClick={() => setDeleteConfirmId(null)}
                    disabled={deleteMutation.isPending}
                    className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                  >
                    {t('common.cancel')}
                  </button>
                  <button
                    onClick={() => deleteMutation.mutate(deleteConfirmId)}
                    disabled={deleteMutation.isPending}
                    className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-rose-500 hover:bg-rose-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                  >
                    {deleteMutation.isPending
                      ? t('automationRules.deleteDialog.deleting')
                      : t('automationRules.deleteDialog.delete')}
                  </button>
                </div>
              </div>
            </div>
          )
        })()}
    </div>
  )
}

function RuleCard({
  rule,
  tags,
  schedules,
  onEdit,
  onToggle,
  onDelete,
  onDuplicate,
  onPreview,
}: {
  rule: AutomationRule
  tags?: { id: string; name: string; is_system?: boolean; system_code?: string | null; display_key?: string | null }[]
  /** Schedules a "start task" action can name; undefined until they are loaded. */
  schedules?: UserTaskSchedule[]
  onEdit: () => void
  onToggle: (active: boolean) => void
  onDuplicate?: () => void
  onDelete: () => void
  onPreview: () => void
}) {
  const { t, i18n } = useTranslation()
  const ruleLabel = displayAutomationRuleName(rule, t)

  const gear = rule.trigger_event === 'on_gear_usage_update'
  const isReadonlySystem = isReadonlySyncRule(rule)

  const readonlyDescriptions: Record<string, string> = {
    electric_sync: t('automationRules.readonly.electricSync'),
    virtual_sync: t('automationRules.readonly.virtualSync'),
    indoor_sync: t('automationRules.readonly.indoorSync'),
  }
  const readonlyDescription = rule.system_type
    ? (readonlyDescriptions[rule.system_type] ?? t('automationRules.readonly.default'))
    : ''

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-4">
      <div className="flex flex-wrap gap-2 items-start justify-between">
        <div
          className={`flex-1 min-w-0 ${!isReadonlySystem ? 'cursor-pointer' : ''}`}
          onClick={!isReadonlySystem ? onEdit : undefined}
        >
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h3 className="text-base font-medium text-neutral-900 dark:text-neutral-100">{ruleLabel}</h3>
            {rule.is_system && isReadonlySystem && (
              <span className="text-xs bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 px-1.5 py-0.5 rounded font-medium">
                {t('automationRules.card.system')}
              </span>
            )}
            <span className="text-xs text-neutral-400 tabular-nums">
              {t('automationRules.card.priority', { priority: rule.priority })}
            </span>

            <span className="text-xs text-neutral-500 dark:text-neutral-400">
              {Object.hasOwn(TRIGGER_LABEL_KEYS, rule.trigger_event)
                ? t(TRIGGER_LABEL_KEYS[rule.trigger_event])
                : t('ruleEditor.unlisted', { value: rule.trigger_event })}
            </span>
            {gear && (
              <span className="text-xs">
                {t(rule.delivery_enabled ? 'automationRules.delivery.enabled' : 'automationRules.delivery.previewOnly')}
              </span>
            )}
            {rule.stop_on_match && (
              <span className="text-xs text-amber-500 tabular-nums">· {t('automationRules.card.stops')}</span>
            )}
            <span className="text-xs text-neutral-400 tabular-nums">
              {t('automationRules.card.timesApplied', { count: rule.times_applied })}
            </span>
            {rule.last_evaluated_at && (
              <span className="text-xs text-neutral-400 tabular-nums">
                ·{' '}
                {t('automationRules.card.lastEvaluated', {
                  date: fmtDateNumeric(rule.last_evaluated_at, undefined, i18n.language),
                })}
                {rule.last_matched_count != null && (
                  <> ({t('automationRules.card.matches', { count: rule.last_matched_count })})</>
                )}
              </span>
            )}
          </div>
          {isReadonlySystem ? (
            <div className="mt-1 text-sm text-neutral-500 dark:text-neutral-400 italic">{readonlyDescription}</div>
          ) : (
            <RuleSummary rule={rule} tags={tags} schedules={schedules} />
          )}
          {Array.isArray(rule.validation_warnings) &&
            rule.validation_warnings
              .filter(warning => typeof warning?.code === 'string' && typeof warning.path === 'string')
              .map(({ path, code }, index) => (
                <p key={index} className="text-sm text-amber-700 dark:text-amber-300">
                  {reasonLabel(code, t)} ({path})
                </p>
              ))}
          {rule.last_warning_code && <RuleWarning rule={rule} />}
        </div>

        {!isReadonlySystem && (
          <div className="flex items-center gap-3 ml-4">
            {/* Toggle */}
            <Toggle
              checked={rule.is_active}
              onChange={active => onToggle(active)}
              aria-label={t('automationRules.card.toggleActive', { name: ruleLabel })}
            />

            <button
              onClick={onPreview}
              className="text-xs px-2 py-1 rounded border border-neutral-300 dark:border-neutral-600 hover:text-accent-DEFAULT cursor-pointer"
            >
              {t(
                gear
                  ? 'automationRules.delivery.review'
                  : rule.is_active
                    ? 'automationRules.card.backfill'
                    : 'automationRules.comparison.simulate',
              )}
            </button>
            <button
              onClick={onDuplicate}
              disabled={!onDuplicate}
              title={t('automationRules.duplicate', { name: ruleLabel })}
              aria-label={t('automationRules.duplicate', { name: ruleLabel })}
              className="text-neutral-500 hover:text-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              <Copy className="w-4 h-4" aria-hidden="true" />
            </button>
            {/* Delete button: disabled with tooltip for system rules, active for user rules */}
            <button
              onClick={rule.is_system ? undefined : onDelete}
              disabled={rule.is_system}
              className="text-neutral-400 hover:text-rose-500 cursor-pointer transition-colors disabled:opacity-40 disabled:cursor-not-allowed disabled:hover:text-neutral-400"
              title={
                rule.is_system
                  ? t('automationRules.card.systemRulesCannotBeDeleted')
                  : t('automationRules.card.deleteRule')
              }
            >
              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 4c.84 0 1.673.025 2.5.075V3.75c0-.69-.56-1.25-1.25-1.25h-2.5c-.69 0-1.25.56-1.25 1.25v.325C8.327 4.025 9.16 4 10 4zM8.58 7.72a.75.75 0 00-1.5.06l.3 7.5a.75.75 0 101.5-.06l-.3-7.5zm4.34.06a.75.75 0 10-1.5-.06l-.3 7.5a.75.75 0 101.5.06l.3-7.5z"
                  clipRule="evenodd"
                />
              </svg>
            </button>
          </div>
        )}
      </div>
    </div>
  )
}

/**
 * Use the same diagnostic text as the preview. Older responses only carry a detail string.
 */
function ruleSaveErrorMessage(err: unknown, t: TFunction): string {
  if (err instanceof ApiError) {
    if (err.status === 400 && typeof err.json?.code === 'string') return reasonLabel(err.json.code, t)
    const detail = typeof err.json?.detail === 'string' ? err.json.detail : err.body
    if (err.status === 400 && detail.includes('invalid rule reference: task_schedule')) {
      return t('automationRules.toasts.scheduleUnavailable')
    }
    return /https?:\/\//i.test(detail) ? t('common.unknownError') : detail
  }
  return err instanceof Error ? err.message : t('tagsPage.unknownError')
}

/** Codes of rule warnings that have their own text under `automationRules.warnings`. */
const RULE_WARNING_CODES = [
  'gear_reference_invalid',
  'task_not_found',
  'task_disabled',
  'task_not_startable',
  'invalid_reference',
  'webhook_not_queued',
] as const

/** Localized text of a rule warning by its code; unknown codes get a generic text. */
function ruleWarningText(code: string, t: TFunction): string {
  return (RULE_WARNING_CODES as readonly string[]).includes(code)
    ? t(`automationRules.warnings.${code}`)
    : t('automationRules.warnings.unknown')
}

/**
 * The last warning a rule raised when it ran, by code (the server's own
 * message is German-only and not shown) with the time it was raised.
 */
function RuleWarning({ rule }: { rule: AutomationRule }) {
  const { t, i18n } = useTranslation()
  if (!rule.last_warning_code) return null
  const at = rule.last_warning_at ? new Date(rule.last_warning_at) : null
  const time = at && !Number.isNaN(at.getTime()) ? fmtDateTimeMedium(at, undefined, i18n.language) : null
  return (
    <div
      role="status"
      className="mt-2 rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
    >
      <span>{ruleWarningText(rule.last_warning_code, t)}</span>
      {time && (
        <span className="ml-2 text-xs opacity-80 tabular-nums">{t('automationRules.card.warningAt', { time })}</span>
      )}
    </div>
  )
}
