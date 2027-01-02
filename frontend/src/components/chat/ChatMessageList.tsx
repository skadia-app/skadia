import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { PersistedChatMetadata } from '@/api/chat'
import type { StreamToolCall } from './toolEvents'
import { cn } from '@/lib/utils'
import MarkdownContent from '@/components/MarkdownContent'
import ToolCallCard from './ToolCallCard'
import ChatToolConfirm, { type ToolConfirmRequest } from './ChatToolConfirm'
import ChatToolAutoConfirmed from './ChatToolAutoConfirmed'
import type { SessionGrantChange } from './useSessionWriteTrust'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { localeForLanguage } from '@/i18n/languages'
import { renderAgentCode, type AgentCodeParams } from './agentCodes'
import { fmtNumber } from '@/lib/format'

export interface LoadedToolsDiagnostics {
  names: string[]
  reason?: string
  mode?: string
  preselectedFrom?: Record<string, string>
  evicted?: string[]
}

// Agent-internal tools; they are not data tools and are hidden from the list.
const HELPER_TOOLS = new Set(['load_tools', 'answer_without_tools'])
const KNOWN_MODES = new Set(['full', 'index', 'domains'])
const KNOWN_ORIGINS = new Set(['core', 'core_fill', 'follow_up', 'entity', 'previous_turn', 'load_tools'])
const KNOWN_REASONS = new Set(['budget', 'profile_setting', 'no_context_window'])
const DOES_NOT_FIT_REASONS = new Set(['profile_setting_does_not_fit', 'full_did_not_fit'])

// Text the backend sent as a code: rendered at display time so a language
// switch re-renders it. `fallback` is the backend's English text.
export interface CodedTail {
  code?: string
  params?: AgentCodeParams
  fallback: string
  // Inserted between content and the rendered text.
  separator?: string
}

export interface StreamMessage {
  id: string
  role: 'user' | 'assistant'
  content: string
  codedTail?: CodedTail
  loadedTools?: LoadedToolsDiagnostics
  toolCalls?: StreamToolCall[]
  readStatus?: PersistedChatMetadata['read_status']
  auxiliaryRead?: boolean
  confirmations?: ToolConfirmRequest[]
  isStreaming?: boolean
  isError?: boolean
  usage?: { prompt_tokens: number; completion_tokens: number; total_tokens: number }
  contextUsage?: { prompt_tokens: number; completion_tokens: number; total_tokens: number }
  hops?: number
  stopReason?: 'completed' | 'hop_limit'
  contextWindow?: number
}

export function messageText(
  msg: StreamMessage,
  t: Parameters<typeof renderAgentCode>[0],
  i18n: Parameters<typeof renderAgentCode>[1],
): string {
  const tail = msg.codedTail
  if (!tail) return msg.content
  return msg.content + (tail.separator ?? '') + renderAgentCode(t, i18n, tail.code, tail.params, tail.fallback)
}

interface ChatMessageListProps {
  messages: StreamMessage[]
  onDecision?: (messageID: string, request: ToolConfirmRequest, confirmed: boolean) => void
  thinking?: string | null
  // Grants or revokes the session grant for the confirmations that offer it.
  onSetSessionGrant?: (change: SessionGrantChange) => Promise<void>
}

export default function ChatMessageList({ messages, thinking, onSetSessionGrant, onDecision }: ChatMessageListProps) {
  const { t, i18n } = useTranslation()
  const locale = localeForLanguage(supportedLanguageFrom(i18n.language))
  const bottomRef = useRef<HTMLDivElement>(null)
  const [expandedToolDetails, setExpandedToolDetails] = useState<Set<string>>(() => new Set())

  useEffect(() => {
    if (typeof bottomRef.current?.scrollIntoView === 'function') {
      bottomRef.current.scrollIntoView({ behavior: 'smooth' })
    }
  }, [messages, thinking])

  const textOf = (msg: StreamMessage) => messageText(msg, t, i18n)

  const renderConfirmation = (messageID: string, request: ToolConfirmRequest, key: string | number) =>
    request.source ? (
      <ChatToolAutoConfirmed key={request.confirmationID ?? key} request={request} />
    ) : (
      <ChatToolConfirm
        key={request.confirmationID ?? key}
        request={request}
        onConfirmed={() => onDecision?.(messageID, request, true)}
        onDeclined={() => onDecision?.(messageID, request, false)}
        onSetSessionGrant={onSetSessionGrant}
      />
    )

  // Keep the approval next to its execution, including when a provider
  // reused an ID. Older unnumbered approvals remain separate.
  const renderTools = (msg: StreamMessage) => {
    const remaining = new Set(msg.confirmations)
    const calls = msg.toolCalls?.map((call, i) => {
      const request = call.call_index
        ? msg.confirmations?.find(
            r => r.callIndex === call.call_index && r.toolCallID === call.id && r.tool === call.tool,
          )
        : undefined
      const paired = request && remaining.delete(request) ? request : undefined
      return (
        <div
          key={call.call_index ?? `legacy-${i}`}
          role={paired ? 'group' : undefined}
          aria-label={paired ? call.tool : undefined}
        >
          <ToolCallCard call={call} active={Boolean(msg.isStreaming)} waiting={paired?.status === 'pending'} />
          {paired && renderConfirmation(msg.id, paired, 'approval')}
        </div>
      )
    })
    return (
      <>
        {calls}
        {Array.from(remaining, (request, index) =>
          renderConfirmation(msg.id, request, request.callIndex ?? `legacy-${index}`),
        )}
      </>
    )
  }

  if (messages.length === 0 && !thinking) {
    return (
      <div className="flex-1 flex items-center justify-center text-neutral-400 text-sm">
        {t('chatPage.messages.empty')}
      </div>
    )
  }

  return (
    <div className="flex-1 overflow-y-auto p-4 space-y-4">
      {messages.map(msg => (
        <div key={msg.id} className={cn('flex', msg.role === 'user' ? 'justify-end' : 'justify-start')}>
          <div
            className={cn(
              'max-w-[80%] rounded-xl px-4 py-2 text-sm',
              msg.role === 'user'
                ? 'bg-accent-DEFAULT text-white'
                : msg.isError
                  ? 'border border-red-200 bg-red-50/70 text-neutral-900 dark:border-red-900/70 dark:bg-red-950/20 dark:text-neutral-100'
                  : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100',
            )}
          >
            {msg.loadedTools &&
              msg.loadedTools.names.length > 0 &&
              (() => {
                const detailsId = `tool-details-${msg.id}`
                const expanded = expandedToolDetails.has(msg.id)
                const lt = msg.loadedTools as LoadedToolsDiagnostics
                const visibleTools = lt.names.filter(name => !HELPER_TOOLS.has(name))
                return (
                  <div className="mb-1 rounded border border-neutral-200 dark:border-neutral-700 text-xs text-neutral-500 dark:text-neutral-400">
                    <button
                      type="button"
                      aria-expanded={expanded}
                      aria-controls={detailsId}
                      onClick={() => {
                        setExpandedToolDetails(prev => {
                          const next = new Set(prev)
                          if (next.has(msg.id)) {
                            next.delete(msg.id)
                          } else {
                            next.add(msg.id)
                          }
                          return next
                        })
                      }}
                      className="flex w-full items-center justify-between gap-2 px-3 py-1.5 text-left font-medium hover:bg-neutral-50 dark:hover:bg-neutral-700/40"
                    >
                      <span>{t('chatPage.messages.toolsLoaded', { count: visibleTools.length })}</span>
                      <span aria-hidden="true" className="text-neutral-400">
                        {expanded ? '-' : '+'}
                      </span>
                    </button>
                    {expanded && (
                      <div
                        id={detailsId}
                        className="space-y-1 border-t border-neutral-200 dark:border-neutral-700 px-3 py-2"
                      >
                        {visibleTools.length > 0 && (
                          <div className="space-y-0.5 text-[11px]">
                            {visibleTools.map(name => {
                              const origin = lt.preselectedFrom?.[name]
                              return (
                                <div key={name} className="font-mono break-words">
                                  {name}
                                  {origin && (
                                    <span className="font-sans text-neutral-400">
                                      {' - '}
                                      {KNOWN_ORIGINS.has(origin) ? t(`chatPage.messages.origin.${origin}`) : origin}
                                    </span>
                                  )}
                                </div>
                              )
                            })}
                          </div>
                        )}
                        {(lt.mode || (lt.reason && KNOWN_REASONS.has(lt.reason))) && (
                          <dl className="grid grid-cols-[auto_1fr] gap-x-2 gap-y-0.5 text-[11px]">
                            {lt.mode && (
                              <>
                                <dt className="text-neutral-400">{t('chatPage.messages.mode')}</dt>
                                <dd className="break-words">
                                  {KNOWN_MODES.has(lt.mode) ? t(`chatPage.messages.modes.${lt.mode}`) : lt.mode}
                                </dd>
                              </>
                            )}
                            {lt.reason && KNOWN_REASONS.has(lt.reason) && (
                              <>
                                <dt className="text-neutral-400">{t('chatPage.messages.reason')}</dt>
                                <dd className="break-words">{t(`chatPage.messages.reasons.${lt.reason}`)}</dd>
                              </>
                            )}
                          </dl>
                        )}
                        {lt.reason && DOES_NOT_FIT_REASONS.has(lt.reason) && (
                          <div className="text-[11px] text-amber-700 dark:text-amber-400">
                            {t('chatPage.messages.doesNotFit')}
                          </div>
                        )}
                        {lt.evicted && lt.evicted.length > 0 && (
                          <div className="space-y-0.5 text-[11px]">
                            <div className="text-neutral-400">{t('chatPage.messages.evicted')}</div>
                            <div className="font-mono break-words">{lt.evicted.join(', ')}</div>
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )
              })()}
            {renderTools(msg)}
            {msg.role === 'assistant' ? (
              <>
                {msg.readStatus === 'mixed' && (
                  <div className="mb-1 text-xs font-medium text-amber-800 dark:text-amber-300">
                    {t('chatPage.messages.readMixed')}
                  </div>
                )}
                {msg.isError &&
                  !textOf(msg).trimStart().startsWith(t('chatPage.inline.errorHeading')) &&
                  !textOf(msg).trimStart().startsWith('(Fehler)') && (
                    <div className="mb-1 text-xs font-medium text-red-700 dark:text-red-300">
                      {t('chatPage.inline.errorHeading')}
                    </div>
                  )}
                <div className="prose prose-sm dark:prose-invert max-w-none">
                  {msg.readStatus === 'failed' && msg.codedTail ? (
                    <>
                      <MarkdownContent locale={locale}>{msg.content}</MarkdownContent>
                      <p className="font-medium text-amber-800 dark:text-amber-300">
                        {renderAgentCode(t, i18n, msg.codedTail.code, msg.codedTail.params, msg.codedTail.fallback)}
                      </p>
                    </>
                  ) : (
                    <MarkdownContent locale={locale} streaming={msg.isStreaming}>
                      {textOf(msg)}
                    </MarkdownContent>
                  )}
                  {msg.isStreaming && (
                    <span className="inline-block w-1 h-4 bg-current ml-0.5 animate-pulse align-bottom" />
                  )}
                </div>
                {msg.readStatus === 'none' && (
                  <div className="mt-1 text-xs text-neutral-600 dark:text-neutral-400">
                    {msg.auxiliaryRead ? t('chatPage.messages.auxiliaryOnly') : t('chatPage.messages.noRead')}
                  </div>
                )}
                {msg.readStatus === 'unknown' && (
                  <div className="mt-1 text-xs text-neutral-600 dark:text-neutral-400">
                    {t('chatPage.messages.readUnknown')}
                  </div>
                )}
                {!msg.isStreaming && msg.stopReason === 'hop_limit' && (
                  <div className="mt-1 text-[11px] text-amber-700 dark:text-amber-400">
                    {t('chatPage.messages.hopLimit')}
                  </div>
                )}
                {!msg.isStreaming &&
                  (msg.contextUsage ?? msg.usage) &&
                  (() => {
                    const ctx = msg.contextWindow && msg.contextWindow > 0 ? msg.contextWindow : 32768
                    const ctxUsage = msg.contextUsage ?? msg.usage!
                    const ctxUsed = ctxUsage.prompt_tokens + ctxUsage.completion_tokens || ctxUsage.total_tokens
                    const pct = Math.min(100, Math.round((ctxUsed / ctx) * 100))
                    const showTotal =
                      (msg.hops ?? 0) > 0 &&
                      msg.contextUsage != null &&
                      msg.usage != null &&
                      msg.usage.total_tokens > ctxUsed
                    return (
                      <div className="mt-1 pt-1 border-t border-neutral-200 dark:border-neutral-700 text-[10px] text-neutral-400 dark:text-neutral-500 font-mono tabular-nums flex items-center gap-2 flex-wrap">
                        <span>
                          {t('chatPage.messages.tokenUsage', {
                            used: fmtNumber(ctxUsed, {}, locale),
                            total: fmtNumber(ctx, {}, locale),
                            percent: pct,
                          })}
                        </span>
                        {msg.hops != null && msg.hops > 0 && (
                          <span>&middot; {t('chatPage.messages.hops', { count: msg.hops })}</span>
                        )}
                        {showTotal && msg.usage && (
                          <span>
                            &middot;{' '}
                            {t('chatPage.messages.totalTokens', {
                              total: fmtNumber(msg.usage.total_tokens, {}, locale),
                            })}
                          </span>
                        )}
                        <div className="flex-1 h-1 rounded-full bg-neutral-200 dark:bg-neutral-700 max-w-[80px]">
                          <div
                            className={cn(
                              'h-1 rounded-full',
                              pct > 80 ? 'bg-red-400' : pct > 50 ? 'bg-yellow-400' : 'bg-accent-DEFAULT',
                            )}
                            style={{ width: `${pct}%` }}
                          />
                        </div>
                      </div>
                    )
                  })()}
              </>
            ) : (
              <div className="whitespace-pre-wrap">{textOf(msg)}</div>
            )}
          </div>
        </div>
      ))}
      {thinking && (
        <div className="flex justify-start">
          <div className="bg-neutral-100 dark:bg-neutral-800 rounded-xl px-4 py-2 text-sm text-neutral-500 dark:text-neutral-400 italic">
            {thinking}…
          </div>
        </div>
      )}
      <div ref={bottomRef} />
    </div>
  )
}
