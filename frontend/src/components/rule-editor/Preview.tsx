import { useEffect, useId, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { AutomationRule, CountingArea } from '@/api/types'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'
import {
  applyRules,
  applySingleRule,
  dryRunAllRules,
  dryRunSingleRule,
  setGearDelivery,
  type ApplyResult,
  type ApplyRuleOptions,
  type ComparisonState,
  type RuleComparison,
  type DryRunSingleResult,
} from '@/api/rules'
import { fetchTags, type Tag } from '@/api/tags'
import { ModalShell } from '@/components/ui/ModalShell'
import { displayAutomationRuleName, displayTagName } from '@/lib/i18nDisplay'
import { canonicalSportOptions, sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { authSession } from '@/lib/authSession'
import { useCurrentUserId } from '@/providers/UserProvider'
import { isReadonlySyncRule, TRIGGER_LABEL_KEYS, currentLanguage, inputClass } from './catalog'
import { RuleSummary, actionLabel, formatCountingParams } from './Summary'
import { effectiveBranches } from './normalize'
import { fmtNumber } from '@/lib/format'

export function reasonLabel(code: string, t: TFunction) {
  if (code === 'action_trigger' || code === 'field_trigger') return t('ruleEditor.incompatible')
  if (code === 'missing_conditions') return t('ruleEditor.minConditionRequired')
  if (code === 'missing_actions') return t('ruleEditor.minActionRequired')
  if (code === 'invalid_action') return t('automationRules.summary.unknownAction')
  if (code === 'unknown_field') return t('automationRules.summary.unknownField')
  return t(`automationRules.reasons.${code}`, { defaultValue: t('automationRules.reasons.invalid') })
}

// Comparisons carry a column target, while matches name the expanded area.
function effectLabel(
  action: string,
  t: TFunction,
  {
    target,
    area,
    counts,
    retracted_field,
  }: { target?: string; area?: CountingArea; counts?: boolean; retracted_field?: string },
) {
  const field = retracted_field ?? target
  const key = COUNTING_AREAS.find(key => area === key || field === `exclude_from_${key}`)
  if (key && typeof counts === 'boolean') return formatCountingParams({ areas: [key], counts }, t)
  if (key) return `${actionLabel('set_counting', t)} · ${t(`counting.areas.${key}.label`)}`
  if (field && (action === 'set_field' || retracted_field)) {
    const label = t(`automationRules.summary.fields.${field}`, {
      defaultValue: t('automationRules.summary.unknownField'),
    })
    return retracted_field ? label : `${actionLabel(action, t)} ${label}`
  }
  return actionLabel(action, t)
}

// Reasons that one of the two override options lifts.
const ALLOWED_BY_OPTION = ['removed_by_user', 'set_by_hand', 'unknown_origin']

function Side({ value, title }: { value: ComparisonState; title: string }) {
  const { t } = useTranslation()
  return (
    <div>
      <div className="font-medium">{title}</div>
      <p>
        {t(`automationRules.comparison.${value.status}`)}{' '}
        {value.branch_index != null && t('automationRules.comparison.branch', { index: value.branch_index + 1 })}
      </p>
      {value.reasons?.map(code => (
        <p key={code}>{reasonLabel(code, t)}</p>
      ))}
      <ol>
        {value.effects?.map((e, i) => (
          <li
            key={i}
            className={
              e.executable
                ? ''
                : e.reason && ALLOWED_BY_OPTION.includes(e.reason)
                  ? 'text-amber-700 dark:text-amber-300'
                  : 'text-neutral-500 dark:text-neutral-400'
            }
          >
            {e.type === 'retraction' && t('automationRules.comparison.retraction')} {effectLabel(e.action, t, e)}{' '}
            {e.reason
              ? reasonLabel(e.reason, t)
              : t(e.executable ? 'automationRules.comparison.planned' : 'automationRules.comparison.suppressed')}
          </li>
        ))}
      </ol>
    </div>
  )
}

function Comparison({ diff, rules }: { diff: RuleComparison; rules: AutomationRule[] }) {
  const { t } = useTranslation()
  return (
    <section>
      <h4 className="font-medium">{t('automationRules.comparison.title')}</h4>
      <dl className="my-2 flex flex-wrap gap-4 tabular-nums">
        {(['added', 'removed', 'changed', 'skipped'] as const).map(kind => (
          <div key={kind} className="flex items-baseline gap-1">
            <dt>{t(`automationRules.comparison.${kind}`)}</dt>
            <dd className="font-semibold">{diff[`${kind}_count`]}</dd>
          </div>
        ))}
      </dl>
      {diff.items.map(item => {
        const rule = rules.find(rule => rule.id === item.rule_id)
        return (
          <article
            key={item.activity_id + item.rule_id}
            className="py-2 border-t border-neutral-200 dark:border-neutral-700"
          >
            <div className="flex items-baseline flex-wrap gap-2">
              <strong>{t(`automationRules.comparison.${item.kind}`)}</strong>
              {rule ? displayAutomationRuleName(rule, t) : item.rule_id}
              <a className="text-accent-DEFAULT underline break-all" href={`/activities/${item.activity_id}`}>
                {item.activity_id}
              </a>
            </div>
            {item.before_uncertain && (
              <p className="text-amber-700 dark:text-amber-300">{t('automationRules.comparison.uncertain')}</p>
            )}
            <div className="grid gap-2 mt-1 sm:grid-cols-2">
              <Side title={t('automationRules.comparison.before')} value={item.before} />
              <Side title={t('automationRules.comparison.after')} value={item.after} />
            </div>
          </article>
        )
      })}
    </section>
  )
}

function ActivityMatches({
  result,
  rules,
  tags,
}: {
  result: DryRunSingleResult
  rules: AutomationRule[]
  tags?: Tag[]
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  return (
    <section>
      <p>
        {result.total_matches === 0
          ? t('automationRules.preview.noMatchesActive')
          : result.total_matches === 1
            ? t('automationRules.preview.oneMatch')
            : t('automationRules.preview.matchCount', { count: result.total_matches })}
      </p>
      <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
        {result.matches.map(m => (
          <li key={m.activity_id} className="py-1">
            <a href={`/activities/${m.activity_id}`} className="text-accent-DEFAULT hover:underline">
              {m.activity_title || m.activity_id}
            </a>
            <span className="ml-2 text-neutral-500 dark:text-neutral-400">
              {m.started_at}{' '}
              {m.sport_type && sportLabel(m.sport_type, null, { language: currentLanguage(i18n.language) })}{' '}
              {m.distance_m != null && units.formatDistanceCompact(m.distance_m)}
            </span>
            {m.rules?.map((match, index) => {
              const [action, ...parts] = match.action.split(': ')
              const tag = (action === 'add_tag' || action === 'remove_tag') && parts.join(': ')
              const matchedRule = rules.find(r => r.name === match.rule_name)
              const label = effectLabel(action, t, match)
              const effect = match.retracted_field ? `${t('automationRules.comparison.retraction')}: ${label}` : label
              const matchedTag = tag
                ? (tags?.find(item => item.name === tag) ??
                  tags?.find(item => item.name.toLowerCase() === tag.toLowerCase()))
                : undefined
              return (
                <p key={index}>
                  {matchedRule ? displayAutomationRuleName(matchedRule, t) : match.rule_name} → {effect}{' '}
                  {tag && (matchedTag ? displayTagName(matchedTag, t) : tag)}{' '}
                  {match.suppressed && (
                    <span className="text-xs text-neutral-500 dark:text-neutral-400">
                      {match.reason ? reasonLabel(match.reason, t) : t('automationRules.comparison.suppressed')}
                    </span>
                  )}
                </p>
              )
            })}
          </li>
        ))}
      </ul>
    </section>
  )
}

function GearMatches({ result, tags }: { result: DryRunSingleResult; tags?: Tag[] }) {
  const { t } = useTranslation()
  const rule = result.definition
  return (
    <>
      {!rule && <p role="alert">{t('automationRules.reasons.invalid')}</p>}
      {rule && (
        <div className="space-y-1">
          <h4 className="font-medium">{rule.name}</h4>
          <p>
            {t(TRIGGER_LABEL_KEYS[rule.trigger_event])} ·{' '}
            {t('automationRules.card.priority', { priority: rule.priority })} ·{' '}
            {t(rule.is_active ? 'common.active' : 'common.inactive')}{' '}
            {rule.stop_on_match && t('automationRules.card.stops')}
          </p>
          <RuleSummary rule={rule} tags={tags} />
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('automationRules.delivery.hint')}</p>
        </div>
      )}
      <p>
        {t('automationRules.delivery.checked', {
          matches: result.total_matches,
          scanned: result.scanned_gear,
          total: result.total_gear,
        })}
      </p>
      <ul>
        {result.gear_matches?.map(match => (
          <li key={match.gear_id}>
            {match.gear_id}{' '}
            {match.branch_index != null && t('automationRules.comparison.branch', { index: match.branch_index + 1 })}
          </li>
        ))}
      </ul>
    </>
  )
}

function previewTarget(selected: string, rules: AutomationRule[]) {
  const all = selected === 'all' || selected === 'preview'
  const rule = rules.find(item => item.id === selected)
  const gear = rule?.trigger_event === 'on_gear_usage_update'
  const relevantRules = all
    ? rules.filter(item => item.is_active && item.trigger_event !== 'on_gear_usage_update' && !isReadonlySyncRule(item))
    : rule
      ? [rule]
      : []
  const revisions = relevantRules.map(item => [
    item.id,
    item.version,
    item.trigger_event,
    item.is_active,
    item.delivery_enabled,
  ])
  return { selected, all, rule, gear, revisions }
}

function usePreviewRequest(
  userId: string,
  target: ReturnType<typeof previewTarget>,
  applyOptions: ApplyRuleOptions | undefined,
  invalidRange: boolean,
) {
  const session = useId()
  const queryClient = useQueryClient()
  const { selected, all, rule, gear, revisions } = target
  const enabled = !invalidRange && (all || !!rule)
  const scope = JSON.stringify([userId, selected, applyOptions, revisions])
  // Reset before subscribing so a rule change never requests the old page.
  const [page, setPage] = useState({ scope, offset: 0 })
  if (page.scope !== scope) setPage({ scope, offset: 0 })
  const offset = page.scope === scope ? page.offset : 0
  const queryKey = useMemo(() => ['rule-preview', userId, session, scope, offset], [userId, session, scope, offset])
  const query = useQuery<DryRunSingleResult | null>({
    queryKey,
    queryFn: ({ signal }) =>
      all
        ? dryRunAllRules(offset, applyOptions, signal)
        : dryRunSingleRule(selected, !gear, offset, applyOptions, signal),
    enabled,
    // Invalidating a query without data joins the first fetch. A stale null
    // makes even that fetch replaceable without ever authorizing an action.
    initialData: null,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
    gcTime: 0,
  })
  // Offline starts have not yet consumed the signal. Don't resume them
  // on reconnect after leaving this dialog or selection.
  useEffect(
    () => () => {
      void queryClient.cancelQueries({ queryKey, exact: true, fetchStatus: 'paused' })
    },
    [queryClient, queryKey],
  )
  const settled = enabled && query.fetchStatus === 'idle'
  const result = settled && query.isSuccess ? query.data : undefined
  // A paused or failed refresh cannot enable delivery. After an error,
  // keep revocation available if either the list or last preview confirmed it.
  const confirmed = query.data?.definition?.id === selected ? query.data.definition.delivery_enabled : undefined
  function isCurrent() {
    // Invalidations reach the cache before React updates the button.
    const current = queryClient.getQueryState(queryKey)
    return (
      current?.status === 'success' &&
      !current.isInvalidated &&
      current.fetchStatus === 'idle' &&
      current.data === result
    )
  }
  return {
    result,
    approved: query.isError ? confirmed || rule?.delivery_enabled : (confirmed ?? rule?.delivery_enabled),
    isCurrent,
    offset,
    setOffset: (offset: number) => setPage({ scope, offset }),
    checking: enabled && !settled,
    failed: settled && query.isError,
    isFetching: query.isFetching,
  }
}

type PreviewWrite =
  | { kind: 'apply'; ruleId?: string; options?: ApplyRuleOptions }
  | { kind: 'delivery'; ruleId: string; body: Parameters<typeof setGearDelivery>[1] }

function previewWrite(
  target: ReturnType<typeof previewTarget>,
  result: DryRunSingleResult | null | undefined,
  approved: boolean | undefined,
  options?: ApplyRuleOptions,
): PreviewWrite | undefined {
  const { selected, rule, all, gear } = target
  if (!gear) {
    if (selected !== 'preview' && (all || rule?.is_active) && result?.comparison)
      return { kind: 'apply', ruleId: all ? undefined : selected, options }
    return
  }
  if (approved) return { kind: 'delivery', ruleId: selected, body: { enabled: false } }
  const definition = result?.definition
  if (
    definition?.id === selected &&
    definition.trigger_event === 'on_gear_usage_update' &&
    result?.target === 'gear' &&
    result.definition_digest &&
    !definition.validation_warnings?.length &&
    effectiveBranches(definition)
  )
    return { kind: 'delivery', ruleId: selected, body: { enabled: true, definition_digest: result.definition_digest } }
}

// An option that lets the run replace the user's own changes, with a notice
// about what the run keeps without it.
function OverrideOption({
  option,
  count = 0,
  activities = 0,
  checked,
  disabled,
  onChange,
}: {
  option: 'overrideTagRemovals' | 'overrideManualValues'
  count?: number
  activities?: number
  checked: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
}) {
  const { t } = useTranslation()
  const notice = option === 'overrideTagRemovals' ? 'manualRemovalsSuppressed' : 'manualValuesKept'
  return (
    <div className="space-y-1">
      <label className="flex items-start gap-2 text-sm cursor-pointer select-none">
        <input
          type="checkbox"
          checked={checked}
          disabled={disabled}
          onChange={e => onChange(e.target.checked)}
          className="mt-0.5 accent-accent-DEFAULT"
        />
        <span>
          <span className="font-medium">{t(`automationRules.preview.${option}`)}</span>
          <span className="block text-xs text-neutral-500 dark:text-neutral-400">
            {t(`automationRules.preview.${option}Hint`)}
          </span>
        </span>
      </label>
      <p aria-live="polite" className="pl-5 text-xs text-amber-700 dark:text-amber-300">
        {count > 0 && !checked && (
          <>
            {t(`automationRules.preview.${notice}`, { count })}
            {activities > 0 && (
              <> {t('automationRules.preview.manualRemovalsAffectedActivities', { count: activities })}</>
            )}
          </>
        )}
      </p>
    </div>
  )
}

export function RulePreview({
  selected,
  rules,
  onClose,
  onApplied,
}: {
  selected: string
  rules: AutomationRule[]
  onClose: () => void
  onApplied: (result: ApplyResult) => void
}) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const userId = useCurrentUserId()
  const [overrideTagRemovals, setOverrideTagRemovals] = useState(false)
  const [overrideManualValues, setOverrideManualValues] = useState(false)
  const target = previewTarget(selected, rules)
  const { rule, gear } = target
  const { data: tags } = useQuery({
    queryKey: ['tags', userId],
    queryFn: fetchTags,
  })
  const [filters, setFilters] = useState({ from: '', to: '', sport_type: '' })
  const { from, to, sport_type } = filters
  const sports = canonicalSportOptions(currentLanguage(i18n.language))
  const invalidRange = !gear && !!from && !!to && from > to
  function changeFilter(key: keyof typeof filters, value: string) {
    setFilters(current => ({ ...current, [key]: value }))
  }
  const applyOptions =
    !gear && (overrideTagRemovals || overrideManualValues || from || to || sport_type)
      ? {
          ...(from && { from }),
          ...(to && { to }),
          ...(sport_type && { sport_type }),
          ...(overrideTagRemovals && { override_tag_removals: true }),
          ...(overrideManualValues && { override_manual_values: true }),
        }
      : undefined
  const { result, approved, isCurrent, offset, setOffset, checking, failed, isFetching } = usePreviewRequest(
    userId,
    target,
    applyOptions,
    invalidRange,
  )
  const write = previewWrite(target, result, approved, applyOptions)
  const fallbackManualRemovalCount =
    result?.comparison?.items.reduce(
      (count, item) => count + (item.after.effects?.filter(effect => effect.reason === 'removed_by_user').length ?? 0),
      0,
    ) ?? 0
  const hasAuthoritativeSuppressedTotals = result?.suppressed_tag_removals_total != null
  const manualRemovalCount = hasAuthoritativeSuppressedTotals
    ? (result.suppressed_tag_removals_total ?? 0)
    : fallbackManualRemovalCount
  const manualRemovalActivityCount = hasAuthoritativeSuppressedTotals
    ? result.suppressed_tag_removal_activities_total
    : undefined
  const mutation = useMutation({
    // A paused mutation resumes with the latest callbacks. Keep the intent
    // and account from the click even if a refresh replaces the preview.
    mutationFn: async ({ action, owner, revision }: { action: PreviewWrite; owner: string; revision: number }) => {
      if (owner !== userId || revision !== authSession.revision) throw new Error('No active account')
      if (action.kind === 'delivery') await setGearDelivery(action.ruleId, action.body)
      else
        onApplied(
          action.ruleId ? await applySingleRule(action.ruleId, action.options) : await applyRules(action.options),
        )
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
      onClose()
    },
    onError: () => queryClient.invalidateQueries({ queryKey: ['automation-rules'] }),
  })
  const title = t(gear ? 'automationRules.delivery.review' : 'automationRules.preview.title')
  const pending = mutation.isPending
  const close = () => {
    if (!pending) onClose()
  }
  return (
    <ModalShell
      ariaLabel={title}
      onClose={close}
      maxWidth="max-w-3xl"
      className="flex flex-col max-h-[90dvh] w-full mx-3 gap-3 text-neutral-900 dark:text-neutral-100"
    >
      <h3 className="text-lg font-semibold">{title}</h3>
      <div className="overflow-y-auto space-y-3 text-sm break-words">
        {!gear && (
          <fieldset disabled={pending} className="grid gap-2 sm:grid-cols-3">
            {(['from', 'to'] as const).map(key => (
              <label key={key} className="grid gap-1">
                {t(`automationRules.preview.${key}`)}
                <input
                  type="date"
                  className={inputClass + ' min-w-0'}
                  value={filters[key]}
                  onChange={event => changeFilter(key, event.target.value)}
                  aria-invalid={invalidRange}
                />
              </label>
            ))}
            <label className="grid gap-1">
              {t('automationRules.preview.sport')}
              <select
                className={inputClass + ' min-w-0'}
                value={sport_type}
                onChange={event => changeFilter('sport_type', event.target.value)}
              >
                <option value="">{t('automationRules.preview.allSports')}</option>
                {sports.map(sport => (
                  <option key={sport.value} value={sport.value}>
                    {sport.label}
                  </option>
                ))}
              </select>
            </label>
          </fieldset>
        )}
        {invalidRange && <p role="alert">{t('automationRules.preview.invalidRange')}</p>}
        {!gear && (
          <div className="space-y-2">
            <OverrideOption
              option="overrideTagRemovals"
              count={manualRemovalCount}
              activities={manualRemovalActivityCount}
              checked={overrideTagRemovals}
              disabled={pending}
              onChange={setOverrideTagRemovals}
            />
            <OverrideOption
              option="overrideManualValues"
              count={result?.kept_manual_values_total}
              activities={result?.kept_manual_value_activities_total}
              checked={overrideManualValues}
              disabled={pending}
              onChange={setOverrideManualValues}
            />
          </div>
        )}
        {checking && <p>{t('automationRules.actions.checking')}</p>}
        {failed && <p role="alert">{t('automationRules.toasts.previewFailed')}</p>}
        {result &&
          (gear ? (
            <GearMatches result={result} tags={tags} />
          ) : (
            <>
              {rule && (
                <>
                  <h4 className="font-medium">
                    {displayAutomationRuleName(rule, t)} · {t(TRIGGER_LABEL_KEYS[rule.trigger_event])}
                  </h4>
                  <RuleSummary rule={rule} tags={tags} />
                </>
              )}
              <div aria-live="polite">
                <p className="font-medium">
                  {t('automationRules.preview.scope', {
                    sport:
                      sports.find(sport => sport.value === sport_type)?.label ?? t('automationRules.preview.allSports'),
                    from: from || t('automationRules.preview.noStart'),
                    to: to || t('automationRules.preview.noEnd'),
                  })}
                </p>
                {result.scanned_activities != null && result.total_activities != null && (
                  <p>
                    {t(result.scan_capped ? 'automationRules.preview.scanCapped' : 'automationRules.preview.checked', {
                      scanned: fmtNumber(result.scanned_activities, {}, i18n.language),
                      total: fmtNumber(result.total_activities, {}, i18n.language),
                    })}
                  </p>
                )}
              </div>
              {result.comparison && <Comparison diff={result.comparison} rules={rules} />}
              <ActivityMatches result={result} rules={rules} tags={tags} />
            </>
          ))}
      </div>
      {write?.kind === 'apply' && (
        <p className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200">
          {t('automationRules.comparison.warning')}{' '}
          {t(`automationRules.comparison.${overrideManualValues ? 'manualValuesReplaced' : 'manualValuesKept'}`)}
        </p>
      )}
      {mutation.isError && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {t(gear ? 'automationRules.delivery.failed' : 'automationRules.toasts.ruleCouldNotBeApplied')}
        </p>
      )}
      <div className="flex flex-wrap gap-3 items-center justify-end text-sm">
        {offset > 0 && (
          <button
            disabled={pending}
            className="text-accent-DEFAULT hover:underline"
            onClick={() => setOffset(offset - 50)}
          >
            {t('common.back')}
          </button>
        )}
        {(result?.truncated || result?.comparison?.truncated) && (
          <button
            disabled={pending}
            className="text-accent-DEFAULT hover:underline"
            onClick={() => setOffset(offset + 50)}
          >
            {t('common.next')}
          </button>
        )}
        <button disabled={pending} className="ml-auto cursor-pointer hover:underline" onClick={close}>
          {t('common.cancel')}
        </button>
        {write && (
          <button
            disabled={pending || isFetching || mutation.isError}
            className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
            onClick={() => {
              if ((write.kind === 'delivery' && !write.body.enabled) || isCurrent())
                mutation.mutate({ action: write, owner: userId, revision: authSession.revision })
            }}
          >
            {t(
              gear
                ? approved
                  ? 'automationRules.delivery.revoke'
                  : 'automationRules.delivery.enable'
                : 'automationRules.actions.applyNow',
            )}
          </button>
        )}
      </div>
    </ModalShell>
  )
}
