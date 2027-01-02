import { useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { AgentOperation, AgentOperationAccess } from '@/api/agentOperations'
import { Spinner } from '@/components/ui/Spinner'
import { fmtDateTimeMedium } from '@/lib/format'
import {
  AGENT_CHANGES_KEY,
  accessLabel,
  changeAccessName,
  changeStateKey,
  type NamedAccess,
  useAgentOperations,
} from './agentChanges'
import { LoadError, ShowMore } from './listParts'
import { useChangeText } from './useChangeText'

const KEY = `${AGENT_CHANGES_KEY}.history`

function HistoryEntry({ operation, known }: { operation: AgentOperation; known: NamedAccess[] }) {
  const { t } = useTranslation()
  const { title } = useChangeText(operation)
  return (
    <li
      tabIndex={-1}
      className="space-y-0.5 rounded-lg px-3 py-2.5 outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT sm:px-4"
    >
      <p className="text-sm text-neutral-900 wrap-anywhere dark:text-neutral-100">{title}</p>
      <p className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-neutral-500 wrap-anywhere dark:text-neutral-400">
        <span className="font-medium text-neutral-700 dark:text-neutral-300">
          {t(`${AGENT_CHANGES_KEY}.states.${changeStateKey(operation)}`)}
        </span>
        <span>{changeAccessName(operation.access, known, t)}</span>
        <time dateTime={operation.requested_at}>{fmtDateTimeMedium(operation.requested_at)}</time>
      </p>
    </li>
  )
}

/** What connected programs changed or wanted to change, newest first. */
export function AgentChangeHistory({ known }: { known: NamedAccess[] }) {
  const { t } = useTranslation()
  const filterId = useId()
  const [accessId, setAccessId] = useState('')
  // The unfiltered list also names the accesses, so it stays loaded.
  const all = useAgentOperations('all')
  const filtered = useAgentOperations('all', accessId || undefined)
  const entries = useRef<HTMLUListElement>(null)
  const accesses = all.data?.pages[0]?.accesses ?? []
  // Nothing was ever changed.
  if (accesses.length === 0 && !all.isError) return null

  const operations = filtered.data?.pages.flatMap(page => page.operations)
  const label = (access: AgentOperationAccess) => {
    const name = accessLabel(access, known, t)
    return access.ended ? t(`${KEY}.endedAccess`, { name }) : name
  }

  return (
    <div className="space-y-3 border-t border-neutral-100 pt-4 dark:border-neutral-800">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="min-w-0">
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{t(`${KEY}.title`)}</h3>
          <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">{t(`${KEY}.description`)}</p>
        </div>
        {accesses.length > 1 && (
          <div className="flex min-w-0 items-center gap-2">
            <label htmlFor={filterId} className="text-sm text-neutral-700 dark:text-neutral-300">
              {t(`${KEY}.filter`)}
            </label>
            <select
              id={filterId}
              value={accessId}
              onChange={e => setAccessId(e.target.value)}
              className="min-w-0 max-w-60 rounded-md border border-neutral-300 bg-white px-2 py-1 text-sm text-neutral-900 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
            >
              <option value="">{t(`${KEY}.allAccesses`)}</option>
              {accesses.map(access => (
                <option key={access.id} value={access.id}>
                  {label(access)}
                </option>
              ))}
            </select>
          </div>
        )}
      </div>
      {/* Without a selection both are the same list, and its own error stands below. */}
      {accessId && all.isError && !filtered.isError && <LoadError text={t(`${KEY}.accessesError`)} query={all} />}
      {operations && (
        <ul
          ref={entries}
          className="divide-y divide-neutral-100 rounded-lg border border-neutral-200 dark:divide-neutral-800/80 dark:border-neutral-800"
        >
          {operations.map(operation => (
            <HistoryEntry key={operation.id} operation={operation} known={known} />
          ))}
        </ul>
      )}
      {filtered.isLoading && <Spinner />}
      {filtered.isError && <LoadError text={t(`${KEY}.loadError`)} query={filtered} />}
      <ShowMore query={filtered} list={entries} label={t(`${KEY}.showMore`)} />
    </div>
  )
}
