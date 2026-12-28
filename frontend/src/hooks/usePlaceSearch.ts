import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { apiFetch } from '@/lib/auth'
import { type CoordinateSearchError, parseCoordinateSearch } from '@/lib/coordinateSearch'
import { formatMapCoordinates } from '@/lib/mapCoordinates'

/** Where a result lies; local results carry administrative areas, online ones also postcode and street. */
export interface PlaceSearchArea {
  locality?: string
  municipality?: string
  district?: string
  state?: string
  country_code?: string
  country?: string
  postcode?: string
  street?: string
  housenumber?: string
}

export interface PlaceSearchResult {
  name: string
  type: string
  subtype?: string
  lat: number
  lng: number
  source?: string
  area?: PlaceSearchArea
}

export interface PlaceSearchPoint {
  lat: number
  lng: number
}

type ExternalStatus =
  | 'disabled'
  | 'unconfigured'
  | 'available'
  | 'cached'
  | 'unreachable'
  | 'rate_limited'
  | 'requires_user_confirmation'
  | 'skipped_by_privacy_policy'
  | 'skipped'

interface PlaceSearchResponse {
  results: PlaceSearchResult[] | null
  external_status?: ExternalStatus
  rate_limit?: { reset_at?: string }
  online?: { enabled: boolean; suggested: boolean }
  address_detected?: boolean
  reference_country_code?: string
}

export const PLACE_SEARCH_MIN_LENGTH = 2
export const PLACE_SEARCH_DEBOUNCE_MS = 500
const PLACE_SEARCH_LIMIT = 5

/**
 * State of the online search of the current query:
 * idle (not run), loading, done, rate_limited or unreachable.
 */
export type OnlineSearchState = 'idle' | 'loading' | 'done' | 'rate_limited' | 'unreachable'

/**
 * The note or entry at the end of the result list, at most one, by priority:
 * the online search runs, failed (limit, unreachable), found nothing new; or
 * the entry to search online; or the hint that house numbers and postcodes
 * need the online search; or nothing found at all.
 */
export type PlaceSearchEndState =
  | { kind: 'onlineLoading' }
  | { kind: 'rateLimited'; resetAt?: Date }
  | { kind: 'unreachable' }
  | { kind: 'onlineNothingNew' }
  | { kind: 'searchOnline' }
  | { kind: 'addressHint' }
  | { kind: 'nothingFound' }
  | { kind: CoordinateSearchError }

/** A selectable row of the list: a result, or the entry that starts the online search. */
export type PlaceSearchItem = { kind: 'result'; result: PlaceSearchResult } | { kind: 'searchOnline' }

export interface UsePlaceSearchOptions {
  /**
   * Returns the reference point (the map centre) that ranks results by
   * distance; read when the local search starts and reused for its online
   * search.
   */
  getReference?: () => PlaceSearchPoint | null | undefined
  /** Interface language, sent so online results come in it. */
  lang?: string
  /** Recognizes coordinate inputs locally before starting any place search. */
  coordinates?: boolean
}

export interface UsePlaceSearchResult {
  query: string
  /** Results of the local map data, or one coordinate result. */
  results: PlaceSearchResult[]
  coordinateResult: PlaceSearchResult | null
  /** Online results that no local result already covers. */
  onlineResults: PlaceSearchResult[]
  /** Selectable rows in display order: local results, online results, the online entry. */
  items: PlaceSearchItem[]
  endState: PlaceSearchEndState | null
  /** Country of the reference point; results there show no country. */
  referenceCountryCode?: string
  isOpen: boolean
  /** The local search is pending or running. */
  isLoading: boolean
  isOnlineLoading: boolean
  activeIndex: number
  /** Sets the query from user input and searches after a short pause. */
  changeQuery: (value: string) => void
  /** Puts a chosen result's name into the field without searching again. */
  choose: (result: PlaceSearchResult) => void
  /** Starts the online search of the current query ("search online"). */
  searchOnline: () => void
  /** Shows the hint for a malformed or out-of-range coordinate query. */
  confirmCoordinateError: () => boolean
  clear: () => void
  /** Closes the list and cancels a pending or running search (Escape). */
  dismiss: () => void
  setOpen: (open: boolean) => void
  /** Moves the keyboard selection by `step`, wrapping around the rows. */
  moveActive: (step: 1 | -1) => void
}

interface LocalOutcome {
  query: string
  reference: PlaceSearchPoint | null
  online: { enabled: boolean; suggested: boolean }
  addressDetected: boolean
  referenceCountryCode?: string
}

/** Lower-case name without accents and surrounding space, to compare names. */
export function normalizePlaceName(name: string): string {
  return name.normalize('NFD').replace(/\p{M}/gu, '').trim().toLowerCase()
}

function resultKind(r: PlaceSearchResult): 'street' | 'address' | 'place' {
  if (r.type === 'street' || r.type === 'address') return r.type
  return 'place'
}

/**
 * Drops online results a local result already shows: the same kind (street
 * or place), name and municipality. Addresses are never duplicates, the
 * local map data has none.
 */
export function dedupeOnlineResults(local: PlaceSearchResult[], online: PlaceSearchResult[]): PlaceSearchResult[] {
  const seen = new Set(
    local.map(r => `${resultKind(r)}|${normalizePlaceName(r.name)}|${normalizePlaceName(r.area?.municipality ?? '')}`),
  )
  return online.filter(
    r =>
      resultKind(r) === 'address' ||
      !seen.has(`${resultKind(r)}|${normalizePlaceName(r.name)}|${normalizePlaceName(r.area?.municipality ?? '')}`),
  )
}

/**
 * Place search (`/api/v1/geo/search`): the local map data while typing; when
 * the user turned the online search on, the list offers "search online", and
 * only choosing it sends the query online: one request per choice, never
 * while typing. One abort controller covers both requests of a query; a new
 * input aborts them, and results of an earlier query never show for a newer
 * one.
 */
export function usePlaceSearch(options: UsePlaceSearchOptions = {}): UsePlaceSearchResult {
  const [query, setQuery] = useState('')
  const [placeResults, setPlaceResults] = useState<PlaceSearchResult[]>([])
  const [coordinateInput, setCoordinateInput] = useState<ReturnType<typeof parseCoordinateSearch>>(null)
  const [coordinateError, setCoordinateError] = useState<CoordinateSearchError | null>(null)
  const [onlineRaw, setOnlineRaw] = useState<PlaceSearchResult[]>([])
  const [local, setLocal] = useState<LocalOutcome | null>(null)
  const [onlineState, setOnlineState] = useState<OnlineSearchState>('idle')
  const [resetAt, setResetAt] = useState<Date | undefined>(undefined)
  const [isOpen, setIsOpen] = useState(false)
  const [isLoading, setIsLoading] = useState(false)
  const [activeIndex, setActiveIndex] = useState(-1)
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const abortRef = useRef<AbortController | null>(null)
  const optionsRef = useRef(options)
  optionsRef.current = options

  const cancelPending = useCallback(() => {
    if (debounceRef.current) {
      clearTimeout(debounceRef.current)
      debounceRef.current = null
    }
    abortRef.current?.abort()
    abortRef.current = null
  }, [])

  useEffect(() => cancelPending, [cancelPending])

  const buildParams = useCallback((q: string, reference: PlaceSearchPoint | null, online: boolean) => {
    const params = new URLSearchParams({
      q,
      type: online ? 'external' : 'all',
      limit: String(PLACE_SEARCH_LIMIT),
      sources: online ? 'external' : 'local',
    })
    if (reference) {
      params.set('lat', String(reference.lat))
      params.set('lng', String(reference.lng))
    }
    const lang = optionsRef.current.lang
    if (lang) params.set('lang', lang)
    return params
  }, [])

  const runOnline = useCallback(
    async (outcome: LocalOutcome, controller: AbortController) => {
      if (abortRef.current !== controller) return
      setOnlineState('loading')
      // The rows change; a kept index would point at another row.
      setActiveIndex(-1)
      try {
        const params = buildParams(outcome.query, outcome.reference, true)
        const resp = await apiFetch(`/api/v1/geo/search?${params.toString()}`, { signal: controller.signal })
        if (!resp.ok) throw new Error(`Geosearch online: ${resp.status}`)
        const data = (await resp.json()) as PlaceSearchResponse
        if (abortRef.current !== controller) return
        if (data.external_status === 'rate_limited') {
          const reset = data.rate_limit?.reset_at ? new Date(data.rate_limit.reset_at) : undefined
          setResetAt(reset && !Number.isNaN(reset.getTime()) ? reset : undefined)
          setOnlineState('rate_limited')
          return
        }
        if (data.external_status === 'disabled' || data.external_status === 'unconfigured') {
          // Turned off meanwhile (setting changed elsewhere): as if it had
          // been off for this search.
          setLocal(prev => (prev ? { ...prev, online: { enabled: false, suggested: false } } : prev))
          setOnlineState('idle')
          return
        }
        if (data.external_status !== 'available' && data.external_status !== 'cached') {
          setOnlineState('unreachable')
          return
        }
        setOnlineRaw(data.results ?? [])
        setOnlineState('done')
        setActiveIndex(-1)
      } catch (err) {
        if (abortRef.current !== controller) return
        if (!(err instanceof Error && err.name === 'AbortError')) {
          console.error('Geocoding online error:', err)
        }
        setOnlineState('unreachable')
      }
    },
    [buildParams],
  )

  const search = useCallback(
    async (q: string) => {
      const controller = new AbortController()
      abortRef.current = controller
      const reference = optionsRef.current.getReference?.() ?? null
      try {
        const params = buildParams(q, reference, false)
        const resp = await apiFetch(`/api/v1/geo/search?${params.toString()}`, { signal: controller.signal })
        if (!resp.ok) throw new Error(`Geosearch: ${resp.status}`)
        const data = (await resp.json()) as PlaceSearchResponse
        if (abortRef.current !== controller) return
        const outcome: LocalOutcome = {
          query: q,
          reference,
          online: data.online ?? { enabled: false, suggested: false },
          addressDetected: data.address_detected ?? false,
          referenceCountryCode: data.reference_country_code,
        }
        setPlaceResults(data.results ?? [])
        setLocal(outcome)
        setIsOpen(true)
        setActiveIndex(-1)
        setIsLoading(false)
      } catch (err) {
        if (abortRef.current !== controller) return
        if (!(err instanceof Error && err.name === 'AbortError')) {
          console.error('Geocoding error:', err)
        }
        abortRef.current = null
        setPlaceResults([])
        setLocal(null)
        setIsOpen(false)
        setIsLoading(false)
      }
    },
    [buildParams],
  )

  const resetResults = useCallback(() => {
    setPlaceResults([])
    setCoordinateInput(null)
    setCoordinateError(null)
    setOnlineRaw([])
    setLocal(null)
    setOnlineState('idle')
    setResetAt(undefined)
    setActiveIndex(-1)
  }, [])

  const changeQuery = useCallback(
    (value: string) => {
      setQuery(value)
      cancelPending()
      resetResults()
      setIsOpen(false)
      const coordinate = optionsRef.current.coordinates ? parseCoordinateSearch(value) : null
      if (coordinate) {
        setCoordinateInput(coordinate)
        setIsOpen(coordinate.kind === 'coordinate')
        setIsLoading(false)
        return
      }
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
    [cancelPending, resetResults, search],
  )

  const searchOnline = useCallback(() => {
    if (!local || onlineState !== 'idle' || !local.online.enabled) return
    let controller = abortRef.current
    if (!controller) {
      controller = new AbortController()
      abortRef.current = controller
    }
    void runOnline(local, controller)
  }, [local, onlineState, runOnline])

  const choose = useCallback(
    (result: PlaceSearchResult) => {
      cancelPending()
      setQuery(result.name)
      setIsOpen(false)
      setIsLoading(false)
      setOnlineState(state => (state === 'loading' ? 'idle' : state))
    },
    [cancelPending],
  )

  const clear = useCallback(() => {
    cancelPending()
    setQuery('')
    resetResults()
    setIsOpen(false)
    setIsLoading(false)
  }, [cancelPending, resetResults])

  const dismiss = useCallback(() => {
    cancelPending()
    setIsOpen(false)
    setIsLoading(false)
    setOnlineState(state => (state === 'loading' ? 'idle' : state))
  }, [cancelPending])

  const setOpen = useCallback((open: boolean) => setIsOpen(open), [])

  const confirmCoordinateError = () => {
    if (!coordinateInput || coordinateInput.kind === 'coordinate') return false
    setCoordinateError(coordinateInput.kind)
    setIsOpen(true)
    return true
  }

  const coordinateResult = useMemo((): PlaceSearchResult | null => {
    if (coordinateInput?.kind !== 'coordinate') return null
    const point = coordinateInput.point
    return { type: 'coordinate', name: formatMapCoordinates(point), ...point }
  }, [coordinateInput])
  const results = useMemo(
    () => (coordinateResult ? [coordinateResult] : placeResults),
    [coordinateResult, placeResults],
  )
  const onlineResults = useMemo(() => dedupeOnlineResults(placeResults, onlineRaw), [placeResults, onlineRaw])

  const endState = useMemo((): PlaceSearchEndState | null => {
    if (coordinateError) return { kind: coordinateError }
    if (!local) return null
    switch (onlineState) {
      case 'loading':
        return { kind: 'onlineLoading' }
      case 'rate_limited':
        return { kind: 'rateLimited', resetAt }
      case 'unreachable':
        return { kind: 'unreachable' }
      case 'done':
        if (onlineResults.length === 0) return { kind: 'onlineNothingNew' }
        return null
    }
    if (local.online.enabled) return { kind: 'searchOnline' }
    if (local.addressDetected) return { kind: 'addressHint' }
    if (placeResults.length === 0) return { kind: 'nothingFound' }
    return null
  }, [coordinateError, local, onlineState, resetAt, onlineResults.length, placeResults.length])

  const items = useMemo((): PlaceSearchItem[] => {
    const rows: PlaceSearchItem[] = [...results, ...onlineResults].map(result => ({ kind: 'result', result }))
    if (endState?.kind === 'searchOnline') rows.push({ kind: 'searchOnline' })
    return rows
  }, [results, onlineResults, endState])

  const moveActive = useCallback(
    (step: 1 | -1) => {
      if (items.length === 0) return
      setActiveIndex(prev => {
        if (step === 1) return prev < items.length - 1 ? prev + 1 : 0
        return prev > 0 ? prev - 1 : items.length - 1
      })
    },
    [items.length],
  )

  return {
    query,
    results,
    coordinateResult,
    onlineResults,
    items,
    endState,
    referenceCountryCode: local?.referenceCountryCode,
    isOpen: isOpen && (items.length > 0 || endState !== null),
    isLoading,
    isOnlineLoading: onlineState === 'loading',
    activeIndex: activeIndex < items.length ? activeIndex : -1,
    changeQuery,
    choose,
    searchOnline,
    confirmCoordinateError,
    clear,
    dismiss,
    setOpen,
    moveActive,
  }
}
