import { useId, useState } from 'react'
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
  type ComparisonState,
  type RuleComparison,
  type DryRunSingleResult,
} from '@/api/rules'
import { fetchTags, type Tag } from '@/api/tags'
import { ModalShell } from '@/components/ui/ModalShell'
import { displayAutomationRuleName, displayTagName } from '@/lib/i18nDisplay'
import { canonicalSportOptions, sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useCurrentUserId } from '@/providers/UserProvider'
import { TRIGGER_LABEL_KEYS, currentLanguage, inputClass } from './catalog'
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
                : e.reason === 'removed_by_user'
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
  const session = useId()
  const [offset, setOffset] = useState(0)
  const [overrideTagRemovals, setOverrideTagRemovals] = useState(false)
  const all = selected === 'all' || selected === 'preview'
  const rule = rules.find(rule => rule.id === selected)
  const gear = rule?.trigger_event === 'on_gear_usage_update'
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
    setOffset(0)
  }
  const applyOptions =
    !gear && (overrideTagRemovals || from || to || sport_type)
      ? {
          ...(from && { from }),
          ...(to && { to }),
          ...(sport_type && { sport_type }),
          ...(overrideTagRemovals && { override_tag_removals: true }),
        }
      : undefined
  const query = useQuery<DryRunSingleResult>({
    queryKey: ['rule-preview', userId, session, selected, gear, offset, applyOptions],
    queryFn: () =>
      all
        ? applyOptions
          ? dryRunAllRules(offset, applyOptions)
          : dryRunAllRules(offset)
        : applyOptions
          ? dryRunSingleRule(selected, !gear, offset, applyOptions)
          : dryRunSingleRule(selected, !gear, offset),
    enabled: !invalidRange && (all || !!rule),
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
    gcTime: 0,
  })
  const result = !invalidRange && query.isSuccess ? query.data : undefined
  const definition = result?.definition
  const approved = definition?.delivery_enabled ?? rule?.delivery_enabled
  const digest = result?.definition_digest
  const grant =
    gear &&
    !approved &&
    definition?.id === selected &&
    definition.trigger_event === 'on_gear_usage_update' &&
    result?.target === 'gear' &&
    !!digest &&
    !definition.validation_warnings?.length &&
    !!effectiveBranches(definition)
  const canApply = !gear && selected !== 'preview' && (all || rule?.is_active) && !!result?.comparison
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
    mutationFn: async () => {
      if (gear) {
        if (approved) await setGearDelivery(selected, { enabled: false })
        else if (grant && digest) await setGearDelivery(selected, { enabled: true, definition_digest: digest })
      } else if (canApply)
        onApplied(
          all
            ? applyOptions
              ? await applyRules(applyOptions)
              : await applyRules()
            : applyOptions
              ? await applySingleRule(selected, applyOptions)
              : await applySingleRule(selected),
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
        {query.isLoading && <p>{t('automationRules.actions.checking')}</p>}
        {query.isError && <p role="alert">{t('automationRules.toasts.previewFailed')}</p>}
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
      {!gear && (
        <div className="space-y-1">
          {manualRemovalCount > 0 && !overrideTagRemovals && (
            <p className="text-xs text-amber-700 dark:text-amber-300">
              {t('automationRules.preview.manualRemovalsSuppressed', { count: manualRemovalCount })}
              {manualRemovalActivityCount != null && manualRemovalActivityCount > 0 && (
                <>
                  {' '}
                  {t('automationRules.preview.manualRemovalsAffectedActivities', { count: manualRemovalActivityCount })}
                </>
              )}
            </p>
          )}
          <label className="flex items-start gap-2 text-sm cursor-pointer select-none">
            <input
              type="checkbox"
              checked={overrideTagRemovals}
              disabled={pending}
              onChange={e => {
                setOverrideTagRemovals(e.target.checked)
                setOffset(0)
              }}
              className="mt-0.5 accent-accent-DEFAULT"
            />
            <span>
              <span className="font-medium">{t('automationRules.preview.overrideTagRemovals')}</span>
              <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                {t('automationRules.preview.overrideTagRemovalsHint')}
              </span>
            </span>
          </label>
        </div>
      )}
      {canApply && (
        <p className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200">
          {t('automationRules.comparison.warning')}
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
        {(canApply || grant || (gear && approved)) && (
          <button
            disabled={pending || query.isFetching || mutation.isError}
            className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
            onClick={() => mutation.mutate()}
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
