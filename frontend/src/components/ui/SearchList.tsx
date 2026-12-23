import { type ReactNode, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

/** Longest list that is shown without a search field. */
const SHORT_LIST = 8

/** Most items shown at once. Lists from the web can have thousands. */
const SHOWN = 100

interface SearchListProps<Item> {
  items: Item[]
  /** Text of an item that the search looks through. */
  searchText: (item: Item) => string
  /** Name of the list and of its search field. */
  label: string
  searchLabel: string
  itemKey: (item: Item) => string | number
  children: (item: Item) => ReactNode
}

/** A list in a box that scrolls. Longer ones can be searched for words in any order. */
export function SearchList<Item>({ items, searchText, label, searchLabel, itemKey, children }: SearchListProps<Item>) {
  const { t } = useTranslation()
  const id = useId()
  const [query, setQuery] = useState('')
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  const matches = items.filter(item => {
    const text = searchText(item).toLowerCase()
    return words.every(word => text.includes(word))
  })

  return (
    <>
      {items.length > SHORT_LIST && (
        <div className="space-y-1">
          <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {searchLabel}
          </label>
          <input
            id={id}
            type="search"
            value={query}
            onChange={e => setQuery(e.target.value)}
            className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
          />
        </div>
      )}
      <ul
        aria-label={label}
        className="max-h-60 overflow-y-auto rounded-md border border-neutral-200 dark:border-neutral-700 divide-y divide-neutral-100 dark:divide-neutral-800 empty:hidden"
      >
        {matches.slice(0, SHOWN).map(item => (
          <li key={itemKey(item)}>{children(item)}</li>
        ))}
      </ul>
      <p role="status" className="empty:mb-0 text-xs text-neutral-500 dark:text-neutral-400">
        {matches.length === 0 && t('searchList.noMatch')}
        {matches.length > SHOWN && t('searchList.more', { count: matches.length - SHOWN })}
      </p>
    </>
  )
}
