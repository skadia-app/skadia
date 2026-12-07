import { useCallback, useEffect, useRef, useState } from 'react'
import { apiFetch } from '@/lib/auth'

export interface PlaceSearchResult {
  name: string
  type: string
  subtype?: string
  lat: number
  lng: number
  source?: string
}

interface PlaceSearchResponse {
  results: PlaceSearchResult[]
}

export const PLACE_SEARCH_MIN_LENGTH = 2
export const PLACE_SEARCH_DEBOUNCE_MS = 500
const PLACE_SEARCH_LIMIT = 5

export interface UsePlaceSearchResult {
  query: string
  results: PlaceSearchResult[]
  isOpen: boolean
  isLoading: boolean
  activeIndex: number
  /** Sets the query from user input and searches after a short pause. */
  changeQuery: (value: string) => void
  /** Puts a chosen result's name into the field without searching again. */
  choose: (result: PlaceSearchResult) => void
  clear: () => void
  /** Closes the list and cancels a pending or running search (Escape). */
  dismiss: () => void
  setOpen: (open: boolean) => void
  /** Moves the keyboard selection by `step`, wrapping around the results. */
  moveActive: (step: 1 | -1) => void
}

/**
 * Place search against the local map data (`/api/v1/geo/search`, streets and
 * places). Results of an earlier query never show for a newer one: typing
 * hides them at once, a newer request aborts the older one, and only the
 * latest request updates results and the loading state.
 */
export function usePlaceSearch(): UsePlaceSearchResult {
  const [query, setQuery] = useState('')
  const [results, setResults] = useState<PlaceSearchResult[]>([])
  const [isOpen, setIsOpen] = useState(false)
  const [isLoading, setIsLoading] = useState(false)
  const [activeIndex, setActiveIndex] = useState(-1)
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const abortRef = useRef<AbortController | null>(null)

  const cancelPending = useCallback(() => {
    if (debounceRef.current) {
      clearTimeout(debounceRef.current)
      debounceRef.current = null
    }
    abortRef.current?.abort()
    abortRef.current = null
  }, [])

  useEffect(() => cancelPending, [cancelPending])

  const search = useCallback(async (q: string) => {
    const controller = new AbortController()
    abortRef.current = controller
    try {
      const params = new URLSearchParams({
        q,
        type: 'all',
        limit: String(PLACE_SEARCH_LIMIT),
        sources: 'local',
      })
      const resp = await apiFetch(`/api/v1/geo/search?${params.toString()}`, { signal: controller.signal })
      if (!resp.ok) throw new Error(`Geosearch: ${resp.status}`)
      const data = (await resp.json()) as PlaceSearchResponse
      if (abortRef.current !== controller) return
      const next = data.results ?? []
      setResults(next)
      setIsOpen(next.length > 0)
      setActiveIndex(-1)
    } catch (err) {
      if (abortRef.current !== controller) return
      if (!(err instanceof Error && err.name === 'AbortError')) {
        console.error('Geocoding error:', err)
      }
      setResults([])
      setIsOpen(false)
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null
        setIsLoading(false)
      }
    }
  }, [])

  const changeQuery = useCallback(
    (value: string) => {
      setQuery(value)
      cancelPending()
      setResults([])
      setIsOpen(false)
      setActiveIndex(-1)
      const trimmed = value.trim()
      if (trimmed.length < PLACE_SEARCH_MIN_LENGTH) {
        setIsLoading(false)
        return
      }
      setIsLoading(true)
      debounceRef.current = setTimeout(() => {
        debounceRef.current = null
        void search(trimmed)
      }, PLACE_SEARCH_DEBOUNCE_MS)
    },
    [cancelPending, search],
  )

  const choose = useCallback(
    (result: PlaceSearchResult) => {
      cancelPending()
      setQuery(result.name)
      setIsOpen(false)
      setIsLoading(false)
    },
    [cancelPending],
  )

  const clear = useCallback(() => {
    cancelPending()
    setQuery('')
    setResults([])
    setIsOpen(false)
    setIsLoading(false)
    setActiveIndex(-1)
  }, [cancelPending])

  const dismiss = useCallback(() => {
    cancelPending()
    setIsOpen(false)
    setIsLoading(false)
  }, [cancelPending])

  const moveActive = useCallback(
    (step: 1 | -1) => {
      if (results.length === 0) return
      setActiveIndex(prev => {
        if (step === 1) return prev < results.length - 1 ? prev + 1 : 0
        return prev > 0 ? prev - 1 : results.length - 1
      })
    },
    [results.length],
  )

  return {
    query,
    results,
    isOpen,
    isLoading,
    activeIndex,
    changeQuery,
    choose,
    clear,
    dismiss,
    setOpen: setIsOpen,
    moveActive,
  }
}
