import { useId, useLayoutEffect, useRef, useState } from 'react'
import { type InfiniteData, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  type AgentOperation,
  type AgentOperationDecision,
  type AgentOperationPage,
  approveAgentOperation,
  declineAgentOperation,
} from '@/api/agentOperations'
import ConfirmationPreview from '@/components/chat/ConfirmationPreview'
import { fmtDateTimeMedium } from '@/lib/format'
import { useToast } from '@/lib/toast'
import {
  AGENT_CHANGES_KEY as KEY,
  AGENT_OPERATIONS_KEY,
  changeAccessName,
  changeError,
  changeStateKey,
  invalidateChangedData,
  type NamedAccess,
  outcomeUnclear,
  requestGone,
} from './agentChanges'
import { useChangeText, useChangeTitle } from './useChangeText'

interface AgentChangeCardProps {
  operation: AgentOperation
  known: NamedAccess[]
  /** The change deletes something for good, or nothing is known about it. */
  destructive: boolean
  /** The list has just moved: a click now may have been meant for something else. */
  resting: boolean
}

/** One change that waits: who wants it, what it does, what cannot be undone, and the decision. */
export function AgentChangeCard({ operation, known, destructive, resting }: AgentChangeCardProps) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const id = useId()
  const card = useRef<HTMLLIElement>(null)
  const { title, reach, previewText, rulePreview } = useChangeText(operation)
  const titleOf = useChangeTitle()
  // Another content than the one shown here before, whoever found out about it.
  const [shownHash, setShownHash] = useState(operation.preview_hash)
  const [changed, setChanged] = useState(false)
  if (operation.preview_hash !== shownHash) {
    setShownHash(operation.preview_hash)
    setChanged(true)
  }

  function replace(next: AgentOperation | null) {
    queryClient.setQueriesData<InfiniteData<AgentOperationPage>>(
      { queryKey: [...AGENT_OPERATIONS_KEY, 'pending'] },
      data =>
        data && {
          ...data,
          pages: data.pages.map(page => ({
            ...page,
            operations: page.operations.flatMap(item => (item.id !== operation.id ? [item] : next ? [next] : [])),
          })),
        },
    )
  }

  // The buttons are disabled a moment after the press, too late for the second press of a double click.
  const deciding = useRef(false)
  const decide = useMutation({
    // Offline the decision fails at once instead of running later unnoticed.
    networkMode: 'always',
    // To approve, pass the hash of the content the user saw.
    mutationFn: ({ approved }: { approved: string | null }): Promise<AgentOperationDecision> =>
      approved === null ? declineAgentOperation(operation.id) : approveAgentOperation(operation.id, approved),
    onSuccess: ({ operation: now }, { approved }) => {
      if (now.state === 'pending') return replace(now)
      replace(null)
      if (now.state === 'executed') invalidateChangedData(queryClient)
      const expected = now.state === (approved === null ? 'declined' : 'executed')
      addToast({
        type: expected ? 'success' : 'info',
        title: t(`${KEY}.${expected ? 'done' : 'alreadyDecided'}.${changeStateKey(now)}`),
        // Another window can have decided about a newer version than the one shown here.
        message: titleOf(now),
        // Not what the user asked for, so it stays until it was read.
        ...(expected ? {} : { duration: 0 }),
      })
    },
    onError: error => {
      const gone = requestGone(error)
      const unclear = outcomeUnclear(error)
      if (unclear) invalidateChangedData(queryClient)
      if (!gone && !unclear) return
      // The card can disappear with the reloaded list, and the explanation with it.
      addToast({ type: gone ? 'info' : 'warning', title: changeError(error, t), message: title, duration: 0 })
      if (gone) replace(null)
    },
    onSettled: () => {
      deciding.current = false
      return queryClient.invalidateQueries({ queryKey: AGENT_OPERATIONS_KEY })
    },
  })

  // A disabled button loses the focus. It stays at this change instead of starting again at the top of the page.
  const locked = decide.isPending || resting
  useLayoutEffect(() => {
    const active = document.activeElement
    if (locked && active?.matches(':disabled') && card.current?.contains(active)) {
      card.current.focus({ preventScroll: true })
    }
  }, [locked])

  function press(approved: string | null) {
    if (deciding.current) return
    deciding.current = true
    decide.mutate({ approved })
  }

  // All changes that show a rule and have no text of their own have the same consequences.
  const consequence = [operation.tool, ...(rulePreview ? ['active_rule'] : [])].find(name =>
    i18n.exists(`${KEY}.consequences.${name}`),
  )
  const error = decide.error && !outcomeUnclear(decide.error) ? changeError(decide.error, t) : null

  return (
    <li
      ref={card}
      data-change={operation.id}
      tabIndex={-1}
      aria-labelledby={`${id}-title`}
      className="space-y-3 outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT rounded-lg border border-neutral-200 p-3 sm:p-4 dark:border-neutral-800"
    >
      <div className="space-y-1">
        <p className="text-xs text-neutral-500 wrap-anywhere dark:text-neutral-400">
          {t(`${KEY}.requestedBy`, {
            name: changeAccessName(operation.access, known, t),
            date: fmtDateTimeMedium(operation.requested_at),
          })}
        </p>
        <h4 id={`${id}-title`} className="text-sm font-medium text-neutral-900 wrap-anywhere dark:text-neutral-100">
          {title}
        </h4>
        {reach && <p className="text-sm text-neutral-700 wrap-anywhere dark:text-neutral-300">{reach}</p>}
      </div>

      {changed && (
        <p
          key={`notice-${operation.preview_hash}`}
          role="alert"
          className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
        >
          {t(`${KEY}.contentChanged`)}
        </p>
      )}

      <div className="rounded-lg bg-neutral-50 empty:hidden dark:bg-neutral-800/50">
        <ConfirmationPreview previewText={previewText} rulePreview={rulePreview} />
      </div>

      <div className="space-y-1 text-sm text-neutral-700 dark:text-neutral-300">
        <p>{t(`${KEY}.consequences.${consequence ?? 'other'}`)}</p>
        {operation.expires_at && (
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t(`${KEY}.expires`, { date: fmtDateTimeMedium(operation.expires_at) })}
          </p>
        )}
      </div>

      {error && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {error}
        </p>
      )}

      {/* A press that began on the earlier content must not decide about the new one. */}
      <div key={`decision-${operation.preview_hash}`} className="flex flex-wrap gap-2">
        <button
          type="button"
          aria-describedby={`${id}-title`}
          onClick={() => press(operation.preview_hash)}
          disabled={locked || !operation.preview_hash}
          className={`cursor-pointer rounded-lg px-3 py-1.5 text-sm font-medium text-white transition-colors disabled:cursor-not-allowed disabled:opacity-50 pointer-coarse:py-2.5 ${
            destructive ? 'bg-red-600 hover:bg-red-700' : 'bg-accent-DEFAULT hover:bg-accent-600'
          }`}
        >
          {t(`${KEY}.actions.approve`)}
        </button>
        <button
          type="button"
          aria-describedby={`${id}-title`}
          onClick={() => press(null)}
          disabled={locked}
          className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1.5 text-sm font-medium text-neutral-700 transition-colors hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 pointer-coarse:py-2.5 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {t(`${KEY}.actions.decline`)}
        </button>
      </div>
    </li>
  )
}
