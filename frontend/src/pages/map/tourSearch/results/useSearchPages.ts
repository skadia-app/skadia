import { useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { ApiError } from '@/api/client'
import { fetchMapSearchPage, type MapSearch, type MapSearchItem, type MapSearchPage } from '@/api/mapSearch'

export interface ListAnchor {
  id: string
  /** Row top relative to the scroll viewport, negative for a partially visible row. */
  offset: number
}

export interface ResultPosition {
  anchor: ListAnchor | null
  selectedId: string | null
}

type Direction = 'before' | 'after'

export function searchFailure(cause: unknown) {
  if (cause instanceof ApiError) {
    if (cause.status === 422 && cause.json?.code === 'map_passages_limit') return 'limit'
    if (cause.status === 504 && cause.json?.code === 'map_passages_timeout') return 'timeout'
  }
  return 'error'
}

export type SearchFailure = ReturnType<typeof searchFailure>
type PageError = { direction: 'initial' | Direction; reason: SearchFailure }

interface Window {
  page: MapSearchPage
  selected: MapSearchItem | null
}

async function initialWindow(
  search: MapSearch,
  { anchor, selectedId }: ResultPosition,
  signal: AbortSignal,
): Promise<Window> {
  const page = await fetchMapSearchPage(search, { anchor_id: anchor?.id }, signal)
  let selected = page.items.find(item => item.id === selectedId)
  // The user can scroll away from a pin. Restore its metadata independently,
  // never from the previous navigation entry or a different result revision.
  if (!selected && selectedId && page.total && page.items.length < page.total && selectedId !== anchor?.id) {
    signal.throwIfAborted()
    const other = await fetchMapSearchPage(search, { anchor_id: selectedId }, signal)
    if (other.revision !== page.revision) throw new ApiError(409, '')
    selected = other.items.find(item => item.id === selectedId)
  }
  return { page, selected: selected ?? null }
}

function extend(page: MapSearchPage, more: MapSearchPage, direction: Direction): MapSearchPage {
  const [first, last] = direction === 'before' ? [more, page] : [page, more]
  if (page.revision !== more.revision || first.next_offset !== last.offset) throw new ApiError(409, '')
  return { ...first, items: [...first.items, ...last.items], next_offset: last.next_offset }
}

function isConflict(error: unknown) {
  return error instanceof ApiError && error.status === 409
}

async function adjacentWindow(search: MapSearch, page: MapSearchPage, direction: Direction, signal: AbortSignal) {
  const offset = direction === 'before' ? Math.max(0, page.offset - page.limit) : page.next_offset
  if (offset === null) return page
  const data = await fetchMapSearchPage(search, { offset, revision: page.revision }, signal)
  signal.throwIfAborted()
  return extend(page, data, direction)
}

// The owning component is keyed by the data predicates and validation epoch.
// Changing either destroys all pending work, including late successful replies.
export function useSearchPages(search: MapSearch, position: RefObject<ResultPosition>, onChanged: () => void) {
  const [result, setResult] = useState<Window | null>(null)
  const [loading, setLoading] = useState<Direction | null>(null)
  const [error, setError] = useState<PageError | null>(null)
  const controller = useRef<AbortController | null>(null)
  useLayoutEffect(() => {
    const request = new AbortController()
    controller.current = request
    initialWindow(search, position.current, request.signal)
      .catch(error => {
        if (!isConflict(error) || request.signal.aborted) throw error
        return initialWindow(search, position.current, request.signal)
      })
      .then(data => {
        if (!request.signal.aborted) setResult(data)
      })
      .catch(cause => {
        if (!request.signal.aborted) setError({ direction: 'initial', reason: searchFailure(cause) })
      })
    return () => request.abort()
  }, [search, position])

  async function load(direction: Direction) {
    const signal = controller.current?.signal
    if (!result || loading || !signal || signal.aborted) return
    setLoading(direction)
    setError(null)
    try {
      const page = await adjacentWindow(search, result.page, direction, signal)
      if (!signal.aborted) setResult({ ...result, page })
    } catch (cause) {
      if (signal.aborted) return
      if (isConflict(cause)) return onChanged()
      setError({ direction, reason: searchFailure(cause) })
    }
    setLoading(null)
  }

  return { result, loading, error, load }
}
