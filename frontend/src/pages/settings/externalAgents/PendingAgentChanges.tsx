import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useLocation } from 'react-router-dom'
import { Spinner } from '@/components/ui/Spinner'
import { useAgentRightsCatalog } from '@/hooks/useAgentRightsCatalog'
import { useHashJump } from '@/hooks/useHashJump'
import { AGENT_CHANGES_ID } from '@/lib/loginAddress'
import { AgentChangeCard } from './AgentChangeCard'
import { AGENT_CHANGES_KEY as KEY, type NamedAccess, useAgentOperations } from './agentChanges'
import { LoadError, ShowMore } from './listParts'

/** Longer than the pause within a double click. */
const REST_MS = 800

/**
 * Keeps the focus in the list and its buttons out of reach for a moment after entries came, went or changed: the next
 * entry may just have moved under the pointer. `shown` names the entries with their content, undefined while loading.
 */
function useMovingList(ids: number[], shown: string | undefined) {
  const list = useRef<HTMLDivElement>(null)
  const focused = useRef<number | null>(null)
  const last = useRef(shown)
  const [resting, setResting] = useState(false)

  useLayoutEffect(() => {
    const first = last.current === undefined
    if (last.current === shown) return
    last.current = shown
    if (first) return
    // Only if the focus went away with the element that had it.
    if (focused.current !== null && document.activeElement === document.body) {
      const entry = list.current?.querySelector<HTMLElement>(`[data-change="${focused.current}"]`)
      ;(entry ?? list.current)?.focus({ preventScroll: true })
    }
    setResting(true)
    const timer = setTimeout(() => setResting(false), REST_MS)
    return () => clearTimeout(timer)
  }, [shown])

  function onFocus(target: EventTarget) {
    const id = Number((target as HTMLElement).closest<HTMLElement>('[data-change]')?.dataset.change)
    focused.current = ids.includes(id) ? id : null
  }
  return { list, resting, onFocus }
}

/** Changes of connected programs that run only after the user approves them. */
export function PendingAgentChanges({ known }: { known: NamedAccess[] }) {
  const { t } = useTranslation()
  const { hash, key } = useLocation()
  const titleId = useId()
  const catalog = useAgentRightsCatalog()
  const query = useAgentOperations('pending')
  const { data, refetch } = query
  const linked = hash === `#${AGENT_CHANGES_ID}`
  useHashJump(linked ? AGENT_CHANGES_ID : undefined)

  // The link can be followed while the page is already open.
  const openedWith = useRef(key)
  useEffect(() => {
    if (!linked || openedWith.current === key) return
    openedWith.current = key
    void refetch()
  }, [linked, key, refetch])

  const operations = data?.pages.flatMap(page => page.operations) ?? []
  const used = (data?.pages[0]?.accesses.length ?? 0) > 0
  const entries = useRef<HTMLUListElement>(null)
  const { list, resting, onFocus } = useMovingList(
    operations.map(operation => operation.id),
    data && operations.map(operation => `${operation.id}:${operation.preview_hash}`).join(),
  )
  // What is not known to be harmless is shown like a deletion, also while the catalog is missing.
  const harmless = new Set(catalog.data?.write_tools.filter(tool => !tool.destructive).map(tool => tool.name))
  // Who never let a program change anything needs no empty list.
  const shown = linked || used || query.isError

  return (
    <div
      ref={list}
      id={AGENT_CHANGES_ID}
      tabIndex={-1}
      role={shown ? 'group' : undefined}
      aria-labelledby={shown ? titleId : undefined}
      onFocus={event => onFocus(event.target)}
      className={
        shown
          ? 'scroll-mt-20 space-y-3 outline-none [&:focus-visible_h3]:underline'
          : 'scroll-mt-20 outline-none empty:hidden'
      }
    >
      {shown && (
        <>
          <div>
            <h3 id={titleId} className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t(`${KEY}.title`)}
            </h3>
            {operations.length > 0 && (
              <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">{t(`${KEY}.description`)}</p>
            )}
          </div>
          {operations.length > 0 && (
            <ul ref={entries} className="space-y-3">
              {operations.map(operation => (
                <AgentChangeCard
                  key={operation.id}
                  operation={operation}
                  known={known}
                  destructive={!harmless.has(operation.tool)}
                  resting={resting}
                />
              ))}
            </ul>
          )}
          {data && operations.length === 0 && !query.hasNextPage && (
            <p className="text-sm text-neutral-700 dark:text-neutral-300">{t(`${KEY}.none`)}</p>
          )}
          {query.isLoading && <Spinner />}
          {query.isError && <LoadError text={t(`${KEY}.loadError`)} query={query} />}
          <ShowMore query={query} list={entries} label={t(`${KEY}.showMore`)} />
        </>
      )}
    </div>
  )
}
