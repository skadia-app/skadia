import { QueryClient, QueryClientProvider, useInfiniteQuery } from '@tanstack/react-query'
import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { answerLater, settle } from '@/test/intersectionObserver'
import { useInfiniteScroll } from './useInfiniteScroll'

type Entry = { isIntersecting: boolean }

/** What a new observer reports, as the browser would. */
let reported: Entry[]
/** Reports `reported` to the observers in place. */
let scrollToEnd: () => void
let readPage: (page: number) => Promise<string>

function List() {
  const query = useInfiniteQuery({
    queryKey: ['list'],
    queryFn: ({ pageParam }) => readPage(pageParam),
    initialPageParam: 0,
    getNextPageParam: (_, pages) => (pages.length < 3 ? pages.length : undefined),
  })
  const { sentinelRef, isLoadingMore } = useInfiniteScroll(query, { rootMargin: '0px' })
  return (
    <>
      <p>{query.data?.pages.join(', ')}</p>
      {isLoadingMore && <p>loading more</p>}
      <div ref={sentinelRef} />
    </>
  )
}

function renderList() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <List />
    </QueryClientProvider>,
  )
  return client
}

beforeEach(() => {
  readPage = vi.fn((page: number) => answerLater(`page ${page}`))
  const observers = new Set<() => void>()
  scrollToEnd = () => observers.forEach(report => report())
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      private connected = true
      constructor(private callback: (entries: Entry[]) => void) {}
      observe() {
        const report = () => this.connected && this.callback(reported)
        observers.add(report)
        setTimeout(report)
      }
      disconnect() {
        this.connected = false
      }
    },
  )
})
afterEach(() => vi.unstubAllGlobals())

it('reads on while the end of the list is in view', async () => {
  reported = [{ isIntersecting: true }]
  renderList()
  await settle()
  expect(screen.getByText('page 0, page 1, page 2')).toBeTruthy()
  expect(readPage).toHaveBeenCalledTimes(3)
})

it('reads nothing more while the end of the list is out of view', async () => {
  reported = [{ isIntersecting: false }]
  renderList()
  await settle()
  expect(screen.getByText('page 0')).toBeTruthy()
  expect(readPage).toHaveBeenCalledTimes(1)
})

it('goes by the newest state when the browser reports several at once', async () => {
  reported = [{ isIntersecting: false }, { isIntersecting: true }]
  renderList()
  await settle()
  expect(readPage).toHaveBeenCalledTimes(3)
})

it('lets a background refresh finish before it reads on', async () => {
  reported = [{ isIntersecting: false }]
  const client = renderList()
  await settle()

  reported = [{ isIntersecting: true }]
  let finishRefresh = () => {}
  readPage = vi.fn((page: number) =>
    page === 0
      ? new Promise<string>(resolve => {
          finishRefresh = () => resolve('page 0 refreshed')
        })
      : answerLater(`page ${page}`),
  )
  act(() => void client.invalidateQueries({ queryKey: ['list'] }))
  // The end comes into view while the refresh runs.
  scrollToEnd()
  await settle()
  expect(readPage).toHaveBeenCalledTimes(1)

  finishRefresh()
  await settle()
  expect(screen.getByText('page 0 refreshed, page 1, page 2')).toBeTruthy()
})

it('reads on when an answer arrives before the list is seen loading', async () => {
  reported = [{ isIntersecting: true }]
  readPage = vi.fn((page: number) => Promise.resolve(`page ${page}`))
  renderList()
  await settle()
  expect(screen.getByText('page 0, page 1, page 2')).toBeTruthy()
  expect(readPage).toHaveBeenCalledTimes(3)
})

it('says that it loads while the pages are read again and more are to come', async () => {
  reported = [{ isIntersecting: false }]
  const client = renderList()
  await settle()
  expect(screen.queryByText('loading more')).toBeNull()

  let finishRefresh = () => {}
  readPage = () =>
    new Promise<string>(resolve => {
      finishRefresh = () => resolve('page 0 refreshed')
    })
  act(() => void client.invalidateQueries({ queryKey: ['list'] }))
  await settle()
  expect(screen.getByText('loading more')).toBeTruthy()

  finishRefresh()
  await settle()
  expect(screen.getByText('page 0 refreshed')).toBeTruthy()
  expect(screen.queryByText('loading more')).toBeNull()
})

it('does not say that it loads while a complete list is read again', async () => {
  reported = [{ isIntersecting: true }]
  const client = renderList()
  await settle()
  expect(screen.getByText('page 0, page 1, page 2')).toBeTruthy()

  readPage = vi.fn(() => new Promise<string>(() => {}))
  act(() => void client.invalidateQueries({ queryKey: ['list'] }))
  await settle()
  expect(readPage).toHaveBeenCalledTimes(1)
  expect(screen.queryByText('loading more')).toBeNull()
})
