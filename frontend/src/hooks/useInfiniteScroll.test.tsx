import { QueryClient, QueryClientProvider, useInfiniteQuery } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { answerLater, settle } from '@/test/intersectionObserver'
import { useInfiniteScroll } from './useInfiniteScroll'

type Entry = { isIntersecting: boolean }

/** What a new observer reports, as the browser would. */
let reported: Entry[]
let readPage: (page: number) => Promise<string>

function List() {
  const query = useInfiniteQuery({
    queryKey: ['list'],
    queryFn: ({ pageParam }) => readPage(pageParam),
    initialPageParam: 0,
    getNextPageParam: (_, pages) => (pages.length < 3 ? pages.length : undefined),
  })
  const { sentinelRef } = useInfiniteScroll(query, { rootMargin: '0px' })
  return (
    <>
      <p>{query.data?.pages.join(', ')}</p>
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
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      private connected = true
      constructor(private callback: (entries: Entry[]) => void) {}
      observe() {
        setTimeout(() => this.connected && this.callback(reported))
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
