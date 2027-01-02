import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight, Wrench } from 'lucide-react'
import { isRecord } from '@/lib/isRecord'
import { cn } from '@/lib/utils'
import type { StreamToolCall } from './toolEvents'

const OUTCOMES = new Set(['succeeded', 'failed', 'blocked', 'declined', 'not_executed', 'unknown'])
const REASONS = new Set([
  'execution_failed',
  'invalid_input',
  'route_preview_gone',
  'route_too_many_points',
  'route_too_long',
  'route_too_large',
  'route_several_lines',
  'route_via_unmatched',
  'route_via_ambiguous',
  'route_unknown_elevation',
  'route_unclear_distance',
  'route_incomplete_details',
  'route_preview_unavailable',
  'call_conflict',
  'outcome_unknown',
  'timeout',
  'cancelled',
  'declined',
  'unavailable',
  'per_step_limit',
  'rate_limited',
  'confirmation_required',
  'sql_arguments',
  'sql_source',
  'sql_catalog',
  'sql_field',
  'sql_grouping',
  'sql_operation',
  'sql_statement',
  'sql_row_size',
  'sql_limit',
  'sql_repeat',
  'invalid_reference',
  'legacy_time_of_day',
  'source_unavailable',
  'not_manual',
])

function formatJson(value: unknown): string {
  if (typeof value !== 'string') return JSON.stringify(value, null, 2)
  try {
    const parsed = JSON.parse(value)
    // Keep the original text if parsing would round a large ID or measurement.
    return JSON.stringify(parsed) === value ? JSON.stringify(parsed, null, 2) : value
  } catch {
    return value
  }
}

interface ToolCallCardProps {
  call: StreamToolCall
  active: boolean
  waiting: boolean
}

export default function ToolCallCard({ call, active, waiting }: ToolCallCardProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const { tool, args, outcome, source, coverage, reason_code } = call
  const preview = call.preview_only ?? tool === 'dry_run_rule'
  const failed = outcome === 'failed' || outcome === 'blocked'
  const status =
    outcome && OUTCOMES.has(outcome)
      ? outcome
      : active && call.running
        ? waiting
          ? 'waiting'
          : 'running'
        : call.call_index || outcome
          ? 'unknown'
          : undefined
  // Reasons other than a missing source stop the simulation before it starts.
  const simulated = isRecord(args) && args.view === 'effects' && (!reason_code || reason_code === 'source_unavailable')
  const labels = [
    source === 'prior_action' && t('chatPage.toolCard.priorAction'),
    source === 'replay' && t('chatPage.toolCard.replay'),
    preview && t('chatPage.toolCard.preview'),
    status &&
      t(`chatPage.toolCard.status.${status === 'unknown' && reason_code === 'in_progress' ? 'in_progress' : status}`),
    coverage === 'partial' && t('chatPage.toolCard.partial'),
    tool === 'dry_run_rule' &&
      outcome === 'succeeded' &&
      t(simulated ? 'chatPage.toolCard.changesSimulated' : 'chatPage.toolCard.changesUnchecked'),
    call.details_limited && t('chatPage.toolCard.limited'),
  ].filter(Boolean)
  const scope =
    outcome === 'succeeded' && coverage === 'complete'
      ? t('chatPage.toolCard.complete')
      : outcome === 'succeeded' && coverage === 'unknown'
        ? t('chatPage.toolCard.unknownScope')
        : undefined
  // Failure summaries can contain technical text. Only display known reasons.
  const reason = reason_code && REASONS.has(reason_code) ? t(`chatPage.toolCard.reason.${reason_code}`) : undefined
  const result = !outcome || outcome === 'succeeded' || outcome === 'unknown' ? call.result : undefined
  const expandable = Boolean(scope || reason || args != null || result)
  return (
    <div className="my-1 rounded border border-neutral-200 dark:border-neutral-700 text-sm">
      <button
        type="button"
        aria-expanded={expandable ? open : undefined}
        disabled={!expandable}
        onClick={() => setOpen(o => !o)}
        className="flex items-center gap-2 w-full px-3 py-1.5 text-left text-neutral-600 dark:text-neutral-300 enabled:hover:bg-neutral-50 dark:enabled:hover:bg-neutral-800 enabled:cursor-pointer transition-colors"
      >
        <Wrench aria-hidden="true" className="w-3 h-3 shrink-0" />
        <span className="min-w-0 text-xs">
          <span className="font-mono break-all">{tool}</span>
          {labels.length > 0 && (
            <span className={cn('font-medium', failed && 'text-red-700 dark:text-red-300')}>
              {' · '}
              {labels.join(' · ')}
            </span>
          )}
        </span>
        {expandable &&
          (open ? (
            <ChevronDown className="w-3 h-3 ml-auto shrink-0" />
          ) : (
            <ChevronRight className="w-3 h-3 ml-auto shrink-0" />
          ))}
      </button>
      {open && expandable && (
        <div className="px-3 py-2 space-y-2 bg-neutral-50 dark:bg-neutral-900/50 border-t border-neutral-200 dark:border-neutral-700">
          {reason && <div className="text-xs">{reason}</div>}
          {scope && <div className="text-xs">{scope}</div>}
          {args != null && (
            <div>
              <div className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 mb-0.5">
                {t('chatPage.toolCard.args')}
              </div>
              <pre className="text-xs text-neutral-500 whitespace-pre-wrap break-all">{formatJson(args)}</pre>
            </div>
          )}
          {result && (
            <div>
              <div className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 mb-0.5">
                {t('chatPage.toolCard.result')}
              </div>
              <pre className="text-xs text-neutral-600 dark:text-neutral-400 whitespace-pre-wrap break-all">
                {formatJson(result)}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
