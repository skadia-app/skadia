import { type RefObject, useLayoutEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'

const LINK =
  'cursor-pointer text-sm text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50 aria-busy:opacity-50'

/** A list that could not be loaded, with another try. */
export function LoadError({
  text,
  query,
}: {
  text: string
  query: { refetch: () => Promise<unknown>; isFetching: boolean }
}) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-wrap items-center gap-3">
      <p role="alert" className="text-sm text-red-500 dark:text-red-400">
        {text}
      </p>
      <button type="button" onClick={() => void query.refetch()} disabled={query.isFetching} className={LINK}>
        {t('common.retry')}
      </button>
    </div>
  )
}

/** Adds the next page to `list` and leads the focus to its first new entry. The entries need a `tabIndex`. */
export function ShowMore({
  label,
  query,
  list,
}: {
  label: string
  query: { data: unknown; fetchNextPage: () => Promise<unknown>; hasNextPage: boolean; isFetchingNextPage: boolean }
  list: RefObject<HTMLUListElement | null>
}) {
  const button = useRef<HTMLButtonElement>(null)
  const loaded = useRef<number | null>(null)
  const { data, isFetchingNextPage } = query

  // A fast answer can arrive without a render in between, so the data count as well.
  useLayoutEffect(() => {
    if (isFetchingNextPage || loaded.current === null) return
    // Everything older can be gone by now, and the button with it.
    const entries = list.current?.children
    const added = entries?.[loaded.current] ?? (button.current ? undefined : entries?.[entries.length - 1])
    loaded.current = null
    // The button goes away with the last page. Whoever went on in the meantime stays there.
    const active = document.activeElement
    if (added instanceof HTMLElement && (active === button.current || active === document.body)) added.focus()
  }, [data, isFetchingNextPage, list])

  function showMore() {
    if (isFetchingNextPage) return
    loaded.current = list.current?.children.length ?? null
    void query.fetchNextPage()
  }

  if (!query.hasNextPage) return null
  return (
    <button
      ref={button}
      type="button"
      onClick={showMore}
      // Not disabled: that would drop the focus.
      aria-busy={isFetchingNextPage}
      className={LINK}
    >
      {label}
    </button>
  )
}
