import { type KeyboardEvent, useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, X } from 'lucide-react'
import {
  confirmChatToolCall,
  writeTrustErrorCode,
  WRITE_TRUST_INSTANCE_LIMIT,
  WRITE_TRUST_MODEL_CHANGED,
  type ConfirmationSource,
} from '@/api/chat'
import { cn } from '@/lib/utils'
import { useConfirmText } from './confirmFormat'
import RuleConfirmationPreview from './RuleConfirmationPreview'
import type { SessionGrantChange } from './useSessionWriteTrust'
import type { WriteSummaryParams } from './writeSummary'

export interface ToolConfirmRequest {
  callIndex?: number
  confirmationID?: string
  toolCallID: string
  tool: string
  args?: unknown
  preview?: unknown
  summary: string
  summaryParams?: WriteSummaryParams
  expiresAtISO: string
  sessionID: string
  status?: 'pending' | 'confirmed' | 'declined' | 'expired' | 'unknown'
  reason?: string
  readOnly?: boolean
  // Set for a write that ran without a click; the card then reports it.
  source?: ConfirmationSource
  // Why this write asks although a write-trust level exists.
  autoConfirmReason?: string
  // True when a session grant would let single changes run without asking.
  sessionAutoConfirmOffer?: boolean
  // Identity hash of the model that asked; a session grant names it. Without
  // it no session grant is offered.
  modelIdentityHash?: string
}

interface ChatToolConfirmProps {
  request: ToolConfirmRequest
  onConfirmed: () => void
  onDeclined: (reason: string) => void
  // Grants or revokes the session grant; rejects with the API error. Without
  // it the confirmation offers no session checkbox.
  onSetSessionGrant?: (change: SessionGrantChange) => Promise<void>
}

const SESSION_GRANT_ERROR_KEYS: Record<string, string> = {
  [WRITE_TRUST_INSTANCE_LIMIT]: 'chatPage.confirm.sessionGrant.instanceLimit',
  [WRITE_TRUST_MODEL_CHANGED]: 'chatPage.confirm.sessionGrant.modelChanged',
}

// Reasons the backend reports in auto_confirm_reason. model_not_trusted is the
// default for users who have not enabled automatic confirmation, so it is
// shown more quietly than the reasons that interrupt an enabled level.
const AUTO_REASONS = [
  'model_not_trusted',
  'instance_limit',
  'foreign_content',
  'choice_step',
  'not_single_object',
  'object_limit',
  'message_limit',
  'sensitive_action',
  'unavailable',
] as const
type AutoReason = (typeof AUTO_REASONS)[number]

function isAutoReason(value: string | undefined): value is AutoReason {
  return AUTO_REASONS.some(reason => reason === value)
}

export default function ChatToolConfirm(props: ChatToolConfirmProps) {
  const r = props.request
  return (
    <ConfirmationCard key={JSON.stringify([r.sessionID, r.callIndex, r.toolCallID, r.confirmationID])} {...props} />
  )
}

function ConfirmationCard({ request, onConfirmed, onDeclined, onSetSessionGrant }: ChatToolConfirmProps) {
  const { t } = useTranslation()
  const labelId = useId()
  const [now, setNow] = useState(() => Date.now())
  const [busy, setBusy] = useState(false)
  const [announcement, setAnnouncement] = useState('')
  const [error, setError] = useState('')
  const [localStatus, setLocalStatus] = useState<ToolConfirmRequest['status']>()
  const [sessionGrant, setSessionGrant] = useState(false)
  const [sessionGrantBusy, setSessionGrantBusy] = useState(false)
  const { cardID, expiresAt, isReadOnly, effectiveStatus, remainingSeconds, expired } = cardState(
    request,
    now,
    localStatus,
  )
  const disabled = isReadOnly || busy || expired || effectiveStatus !== 'pending'
  const { summary: displaySummary, previewText, rulePreview } = useConfirmText(request)
  // A grant is only offered for the model that asked.
  const sessionGrantHash = request.modelIdentityHash

  useEffect(() => {
    if (isReadOnly || effectiveStatus !== 'pending' || expired) return
    const id = window.setInterval(() => setNow(Date.now()), 250)
    return () => window.clearInterval(id)
  }, [isReadOnly, effectiveStatus, expired])

  useEffect(() => {
    if (isReadOnly || effectiveStatus !== 'pending' || expired) return
    if (remainingSeconds === 60 || remainingSeconds === 30 || remainingSeconds === 10) {
      setAnnouncement(t('chatPage.confirm.remainingAnnouncement', { count: remainingSeconds }))
    }
  }, [isReadOnly, effectiveStatus, expired, remainingSeconds, t])

  function handleKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key !== 'Escape' || disabled) return
    event.preventDefault()
    event.stopPropagation()
    void submit(false)
  }

  async function changeSessionGrant(next: boolean, identityHash: string) {
    if (sessionGrantBusy || !onSetSessionGrant) return
    setSessionGrantBusy(true)
    setError('')
    try {
      await onSetSessionGrant(next ? { enabled: true, identityHash } : { enabled: false })
      setSessionGrant(next)
    } catch (err) {
      setError(t(SESSION_GRANT_ERROR_KEYS[writeTrustErrorCode(err)] ?? 'chatPage.confirm.sessionGrant.failed'))
    } finally {
      setSessionGrantBusy(false)
    }
  }

  async function submit(confirmed: boolean) {
    if (disabled || !cardID || Date.now() >= expiresAt) return
    setBusy(true)
    setError('')
    try {
      await confirmChatToolCall(request.sessionID, {
        tool_call_id: request.toolCallID,
        confirmation_id: cardID,
        confirmed,
      })
      if (confirmed) {
        setLocalStatus('confirmed')
        onConfirmed()
      } else {
        setLocalStatus('declined')
        onDeclined('user')
      }
    } catch {
      setLocalStatus('unknown')
      setError(t('chatPage.confirm.sendFailed'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div
      role={isReadOnly ? undefined : 'alertdialog'}
      aria-labelledby={isReadOnly ? undefined : labelId}
      onKeyDown={isReadOnly ? undefined : handleKeyDown}
      className={cn(
        'my-2 rounded-lg border p-3 text-sm',
        disabled
          ? 'border-neutral-300 bg-neutral-50 text-neutral-500 dark:border-neutral-700 dark:bg-neutral-900'
          : 'border-amber-300 bg-amber-50 text-neutral-900 dark:border-amber-700 dark:bg-amber-950/30 dark:text-neutral-100',
      )}
    >
      <div id={labelId} className="font-medium">
        {displaySummary}
      </div>
      <div className="mt-1 font-mono text-[11px] text-neutral-500">{request.tool}</div>
      {rulePreview && <RuleConfirmationPreview preview={rulePreview} />}
      {previewText && (
        <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-md border border-amber-200 bg-white/80 p-2 text-[11px] leading-4 text-neutral-700 dark:border-amber-900/70 dark:bg-neutral-950/60 dark:text-neutral-200">
          {previewText}
        </pre>
      )}
      {!isReadOnly && isAutoReason(request.autoConfirmReason) && (
        <div
          className={cn(
            'mt-2',
            request.autoConfirmReason === 'model_not_trusted'
              ? 'text-[11px] text-neutral-500'
              : 'text-xs text-neutral-600 dark:text-neutral-400',
          )}
        >
          {t(`chatPage.confirm.autoReasons.${request.autoConfirmReason}`)}
        </div>
      )}
      <DecisionStatus request={request} error={error} effectiveStatus={effectiveStatus} isReadOnly={isReadOnly} />
      {!isReadOnly &&
        request.autoConfirmReason !== 'sensitive_action' &&
        request.sessionAutoConfirmOffer &&
        sessionGrantHash &&
        onSetSessionGrant &&
        !disabled && (
          <label className="mt-3 flex cursor-pointer items-start gap-2 text-xs text-neutral-700 dark:text-neutral-300">
            <input
              type="checkbox"
              className="mt-0.5 h-3.5 w-3.5 shrink-0 accent-accent-DEFAULT"
              checked={sessionGrant}
              disabled={sessionGrantBusy}
              onChange={e => void changeSessionGrant(e.target.checked, sessionGrantHash)}
            />
            <span>
              {t('chatPage.confirm.sessionGrant.label')}
              <span className="block text-neutral-500">{t('chatPage.confirm.sessionGrant.hint')}</span>
            </span>
          </label>
        )}
      {!isReadOnly && (
        <>
          <div className="mt-3 flex items-center gap-2">
            <button
              type="button"
              disabled={disabled}
              onClick={() => void submit(true)}
              className="inline-flex h-8 items-center gap-1 rounded-md bg-emerald-600 px-3 text-xs font-medium text-white disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Check className="h-3.5 w-3.5" />
              {t('chatPage.confirm.confirm')}
            </button>
            <button
              type="button"
              disabled={disabled}
              onClick={() => void submit(false)}
              className="inline-flex h-8 items-center gap-1 rounded-md border border-neutral-300 px-3 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-700"
            >
              <X className="h-3.5 w-3.5" />
              {t('chatPage.confirm.cancel')}
            </button>
            {effectiveStatus === 'pending' && (
              <span className="ml-auto text-xs text-neutral-500">
                {expired
                  ? t('chatPage.confirm.unknown')
                  : t('chatPage.confirm.remainingShort', { count: remainingSeconds })}
              </span>
            )}
          </div>
          <div aria-live="polite" className="sr-only">
            {announcement}
          </div>
        </>
      )}
    </div>
  )
}

function cardState(request: ToolConfirmRequest, now: number, localStatus: ToolConfirmRequest['status']) {
  const cardID = request.confirmationID
  const validID = cardID && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(cardID)
  const expiresAt = Date.parse(request.expiresAtISO)
  const isReadOnly = Boolean(request.readOnly || !validID || !request.toolCallID || !Number.isFinite(expiresAt))
  const effectiveStatus =
    request.status && request.status !== 'pending'
      ? request.status
      : (localStatus ?? (isReadOnly ? 'unknown' : request.status))
  const remainingMs = Number.isFinite(expiresAt) ? Math.max(0, expiresAt - now) : 0
  const remainingSeconds = Math.ceil(remainingMs / 1000)
  const expired = effectiveStatus === 'expired' || (!isReadOnly && Number.isFinite(expiresAt) && remainingMs <= 0)
  return { cardID, expiresAt, isReadOnly, effectiveStatus, remainingSeconds, expired }
}

function DecisionStatus({
  request,
  error,
  effectiveStatus,
  isReadOnly,
}: {
  request: ToolConfirmRequest
  error: string
  effectiveStatus: ToolConfirmRequest['status']
  isReadOnly: boolean
}) {
  const { t } = useTranslation()
  return (
    <>
      {error && (effectiveStatus === 'pending' || effectiveStatus === 'unknown') && (
        <div
          role="alert"
          className="mt-2 rounded-md border border-red-200 bg-red-50 px-2 py-1 text-xs text-red-700 dark:border-red-900/70 dark:bg-red-950/30 dark:text-red-200"
        >
          {error}
        </div>
      )}
      {effectiveStatus === 'unknown' && (
        <div className="mt-2 text-xs text-neutral-500">{t('chatPage.confirm.unknown')}</div>
      )}
      {effectiveStatus === 'confirmed' && (
        <div className="mt-2 text-xs text-emerald-700 dark:text-emerald-300">{t('chatPage.confirm.confirmedDone')}</div>
      )}
      {effectiveStatus === 'declined' && (
        <div className="mt-2 text-xs text-neutral-500">
          {request.reason === 'cancelled' ? t('chatPage.toolCard.reason.cancelled') : t('chatPage.confirm.declined')}
        </div>
      )}
      {isReadOnly && effectiveStatus === 'expired' && (
        <div className="mt-2 text-xs text-neutral-500">{t('chatPage.confirm.expired')}</div>
      )}
    </>
  )
}
