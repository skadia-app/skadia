import { Globe } from 'lucide-react'
import type { TFunction } from 'i18next'
import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { PlaceSearchEndState, PlaceSearchResult, UsePlaceSearchResult } from '@/hooks/usePlaceSearch'
import { placeAreaLine, placeSearchLocale } from '@/lib/placeSearchArea'
import { fmtTime } from '@/lib/format'

interface PlaceSearchListProps {
  search: UsePlaceSearchResult
  onSelect: (result: PlaceSearchResult) => void
  /** Id of the listbox; the search field refers to it (placeSearchComboboxProps). */
  listId: string
  /**
   * Whether the hint about house numbers may link to the setting. Only where
   * leaving the page loses no unsaved work (the map view).
   */
  settingsLink?: boolean
  /** Classes of the dropdown; the result rows scroll inside it, the note stays below them. */
  className: string
  /** Text size of the rows. */
  size?: 'sm' | 'xs'
}

/** Id of the row at index i of the list listId. */
export function placeSearchOptionId(listId: string, i: number): string {
  return `${listId}-option-${i}`
}

/** ARIA attributes of the search field that drives a PlaceSearchList. */
export function placeSearchComboboxProps(search: UsePlaceSearchResult, listId: string) {
  return {
    role: 'combobox' as const,
    'aria-expanded': search.isOpen,
    'aria-controls': listId,
    'aria-autocomplete': 'list' as const,
    'aria-activedescendant':
      search.isOpen && search.activeIndex >= 0 && search.activeIndex < search.items.length
        ? placeSearchOptionId(listId, search.activeIndex)
        : undefined,
  }
}

export function handlePlaceSearchKey(
  e: React.KeyboardEvent<HTMLInputElement>,
  search: UsePlaceSearchResult,
  handleSelect: (result: PlaceSearchResult) => void,
) {
  const { items, activeIndex, moveActive, dismiss, isOpen } = search
  if (e.nativeEvent.isComposing) return
  if (e.key === 'Escape') {
    dismiss()
    return
  }
  if (e.key === 'Enter' && search.confirmCoordinateError()) {
    e.preventDefault()
    return
  }
  if (!isOpen || items.length === 0) return
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    moveActive(1)
  } else if (e.key === 'ArrowUp') {
    e.preventDefault()
    moveActive(-1)
  } else if (e.key === 'Enter') {
    const item = items[activeIndex]
    if (item?.kind === 'searchOnline') {
      e.preventDefault()
      search.searchOnline()
      return
    }
    const result = item?.result ?? search.coordinateResult
    if (!result) return
    e.preventDefault()
    handleSelect(result)
  }
}

function endText(t: TFunction, endState: PlaceSearchEndState | null, locale: string): string {
  switch (endState?.kind) {
    case 'onlineLoading':
      return t('placeSearch.onlineLoading')
    case 'rateLimited':
      return endState.resetAt
        ? t('placeSearch.rateLimitedUntil', {
            time: fmtTime(endState.resetAt, undefined, locale),
          })
        : t('placeSearch.rateLimited')
    case 'unreachable':
      return t('placeSearch.unreachable')
    case 'onlineNothingNew':
      return t('placeSearch.onlineNothingNew')
    case 'addressHint':
      return t('placeSearch.addressHint')
    case 'nothingFound':
      return t('placeSearch.nothingFound')
    case 'coordinateFormat':
      return t('map.locationMenu.coordinateSearchFormat')
    case 'coordinateRange':
      return t('map.locationMenu.coordinateSearchRange')
    default:
      return ''
  }
}

/**
 * The result list of a place search: local results with where they lie, the
 * online results below a divider, and at the end the state of the online
 * search or what to try next. The rows are options of a listbox; the note at
 * the end is also announced through a live region that stays mounted.
 */
export default function PlaceSearchList({
  search,
  onSelect,
  listId,
  settingsLink,
  className,
  size = 'sm',
}: PlaceSearchListProps) {
  const { t, i18n } = useTranslation()
  const locale = placeSearchLocale(i18n.language)
  const { items, results, endState, activeIndex, referenceCountryCode, searchOnline, isOpen } = search
  const note = endText(t, endState, locale)
  const textSize = size === 'sm' ? 'text-sm' : 'text-xs'
  const rowClass = (i: number) =>
    `w-full text-left px-3 py-2 ${textSize} cursor-pointer transition-colors ${
      i === activeIndex
        ? 'bg-accent-DEFAULT text-white'
        : 'text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700'
    }`
  // Rows keep the focus in the search field.
  const keepFocus = (e: React.MouseEvent) => e.preventDefault()

  return (
    <>
      <div className="sr-only" aria-live="polite">
        {isOpen ? note : ''}
      </div>
      {isOpen && (
        <div className={className}>
          {items.length > 0 && (
            <ul
              id={listId}
              role="listbox"
              aria-label={t('placeSearch.resultsLabel')}
              className={size === 'sm' ? 'max-h-72 overflow-y-auto' : 'max-h-52 overflow-y-auto'}
            >
              {items.map((item, i) => {
                const id = placeSearchOptionId(listId, i)
                if (item.kind === 'searchOnline') {
                  return (
                    <li
                      key="search-online"
                      id={id}
                      role="option"
                      aria-selected={i === activeIndex}
                      tabIndex={-1}
                      onMouseDown={keepFocus}
                      onClick={searchOnline}
                      onKeyDown={e => {
                        if (e.key === 'Enter') searchOnline()
                      }}
                      className={`${rowClass(i)} flex items-center gap-2`}
                    >
                      <Globe className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
                      <span>{t('placeSearch.searchOnline')}</span>
                    </li>
                  )
                }
                const r = item.result
                const online = i >= results.length
                const areaLine = placeAreaLine(r, referenceCountryCode, locale)
                return (
                  <li
                    key={`${r.source ?? 'local'}-${r.type}-${r.lat}-${r.lng}-${i}`}
                    id={id}
                    role="option"
                    aria-selected={i === activeIndex}
                    tabIndex={-1}
                    onMouseDown={keepFocus}
                    onClick={() => onSelect(r)}
                    onKeyDown={e => {
                      if (e.key === 'Enter') onSelect(r)
                    }}
                    className={`${rowClass(i)} flex items-start gap-2 ${
                      online && i === results.length ? 'border-t border-neutral-200 dark:border-neutral-700' : ''
                    }`}
                  >
                    <span className="min-w-0 flex-1">
                      {online && i === results.length && (
                        <span
                          aria-hidden="true"
                          className={`block pb-1 text-[11px] font-medium uppercase tracking-wide ${
                            i === activeIndex ? 'text-white/80' : 'text-neutral-400 dark:text-neutral-500'
                          }`}
                        >
                          {t('placeSearch.onlineDivider')}
                        </span>
                      )}
                      <span className="line-clamp-2">{r.name}</span>
                      {areaLine && (
                        <span
                          className={`block truncate text-xs ${
                            i === activeIndex ? 'text-white/80' : 'text-neutral-500 dark:text-neutral-400'
                          }`}
                        >
                          {areaLine}
                        </span>
                      )}
                    </span>
                    {online && (
                      <Globe
                        className="w-3.5 h-3.5 mt-0.5 shrink-0"
                        role="img"
                        aria-label={t('placeSearch.onlineResult')}
                      />
                    )}
                  </li>
                )
              })}
            </ul>
          )}
          {note && (
            <p className={`px-3 py-2 ${textSize} text-neutral-500 dark:text-neutral-400`}>
              {endState?.kind === 'addressHint' && settingsLink ? (
                <Trans
                  i18nKey="placeSearch.addressHintLink"
                  components={{
                    settings: <Link to="/settings?tab=karte" className="text-accent-DEFAULT hover:underline" />,
                  }}
                />
              ) : (
                note
              )}
            </p>
          )}
        </div>
      )}
    </>
  )
}
