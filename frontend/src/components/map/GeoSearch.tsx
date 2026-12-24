import { useEffect, useId, useRef, type ChangeEvent, type KeyboardEvent } from 'react'
import type * as maplibregl from 'maplibre-gl'
import { useTranslation } from 'react-i18next'
import PlaceSearchList, { placeSearchComboboxProps } from '@/components/PlaceSearchList'
import { type PlaceSearchResult, usePlaceSearch } from '@/hooks/usePlaceSearch'
import { placeSearchZoom } from '@/lib/placeSearchArea'

export default function GeoSearch({
  mapRef,
  embedded,
  settingsLink,
}: {
  mapRef: React.RefObject<maplibregl.Map | null>
  embedded?: boolean
  /** Lets the hint about house numbers link to the setting; only where leaving loses no work. */
  settingsLink?: boolean
}) {
  const { t, i18n } = useTranslation()
  const search = usePlaceSearch({
    getReference: () => mapRef.current?.getCenter?.() ?? null,
    lang: i18n.language.slice(0, 2),
  })
  const { query, items, isOpen, isLoading, activeIndex, changeQuery, choose, clear, dismiss, setOpen, moveActive } =
    search
  const containerRef = useRef<HTMLDivElement>(null)
  const listId = useId()

  // Close dropdown on outside click
  useEffect(() => {
    function handleClickOutside(e: MouseEvent) {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    document.addEventListener('mousedown', handleClickOutside)
    return () => document.removeEventListener('mousedown', handleClickOutside)
  }, [setOpen])

  const handleChange = (e: ChangeEvent<HTMLInputElement>) => {
    changeQuery(e.target.value)
  }

  const handleSelect = (result: PlaceSearchResult) => {
    const map = mapRef.current
    if (!map) return
    map.flyTo({ center: [result.lng, result.lat], zoom: placeSearchZoom(result, 14), duration: 1500 })
    choose(result)
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape') {
      dismiss()
      return
    }
    if (!isOpen || items.length === 0) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      moveActive(1)
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      moveActive(-1)
    } else if (e.key === 'Enter' && activeIndex >= 0) {
      e.preventDefault()
      const item = items[activeIndex]
      if (!item) return
      if (item.kind === 'result') handleSelect(item.result)
      else search.searchOnline()
    }
  }

  const handleClear = () => {
    clear()
  }

  return (
    <div
      ref={containerRef}
      className={embedded ? 'relative w-80 max-w-full' : 'absolute top-3 left-1/2 -translate-x-1/2 z-10 w-80'}
    >
      <div className="relative">
        <input
          type="text"
          {...placeSearchComboboxProps(search, listId)}
          value={query}
          onChange={handleChange}
          onKeyDown={handleKeyDown}
          onFocus={() => {
            setOpen(true)
          }}
          placeholder={t('mapEditor.geoSearch.placeholder')}
          className="w-full px-3 py-2 pr-8 pointer-coarse:pr-12 text-sm rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 dark:placeholder-neutral-500 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        {(isLoading || search.isOnlineLoading) && (
          <div className="absolute right-8 top-1/2 -translate-y-1/2">
            <div className="w-4 h-4 border-2 border-neutral-300 border-t-orange-500 rounded-full animate-spin" />
          </div>
        )}
        {query && (
          <button
            onClick={handleClear}
            className="absolute right-2 top-1/2 -translate-y-1/2 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
            aria-label={t('mapEditor.geoSearch.clear')}
          >
            <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor" className="w-4 h-4">
              <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
            </svg>
          </button>
        )}
      </div>
      <PlaceSearchList
        search={search}
        onSelect={handleSelect}
        listId={listId}
        settingsLink={settingsLink}
        className="mt-1 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-lg"
      />
    </div>
  )
}
