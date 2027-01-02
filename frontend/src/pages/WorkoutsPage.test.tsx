import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { fetchWorkouts } from '@/api/workouts'
import { i18n } from '@/i18n/i18n'
import { answerLater, failLater, settle } from '@/test/intersectionObserver'
import WorkoutsPage from './WorkoutsPage'

vi.mock('@/api/workouts', () => ({ fetchWorkouts: vi.fn() }))

type Workouts = Awaited<ReturnType<typeof fetchWorkouts>>

/** A full first page and a second one with a single workout. */
const page = (offset: number) =>
  Array.from({ length: offset ? 1 : 20 }, (_, n) => ({
    id: `w${offset + n}`,
    name: `Example workout ${offset + n}`,
  })) as Workouts
const answer = (reply: (offset: number) => Promise<Workouts>) =>
  vi.mocked(fetchWorkouts).mockImplementation((_, offset = 0) => reply(offset))
const offsets = () => vi.mocked(fetchWorkouts).mock.calls.map(([, offset]) => offset)
const click = (key: 'common.retry' | 'workouts.loadMore') =>
  fireEvent.click(screen.getByRole('button', { name: i18n.t(key) }))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <WorkoutsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  answer(offset => answerLater(page(offset)))
})
afterEach(() => {
  // Being online again would read the list once more.
  cleanup()
  onlineManager.setOnline(true)
  vi.resetAllMocks()
})

it('reports a failed first load instead of an empty list and loads after a retry', async () => {
  answer(failLater)
  renderPage()
  await settle()
  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('workouts.loadError'))
  expect(screen.queryByText(i18n.t('workouts.empty'))).not.toBeInTheDocument()

  answer(offset => answerLater(page(offset)))
  click('common.retry')
  await settle()
  expect(screen.getByText('Example workout 0')).toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
})

it('keeps the workouts when the next page fails and loads on after a retry', async () => {
  renderPage()
  await settle()
  answer(failLater)
  click('workouts.loadMore')
  await settle()
  expect(screen.getByText('Example workout 19')).toBeInTheDocument()
  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('workouts.loadError'))
  expect(offsets()).toEqual([0, 20])

  answer(offset => answerLater(page(offset)))
  click('common.retry')
  expect(await screen.findByRole('button', { name: i18n.t('common.loading') })).toBeDisabled()
  await settle()
  expect(screen.getByText('Example workout 20')).toBeInTheDocument()
  expect(offsets()).toEqual([0, 20, 20])
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(screen.queryByRole('button')).not.toBeInTheDocument()
})

it('keeps the workouts when a background refresh fails', async () => {
  const client = renderPage()
  await settle()
  answer(failLater)
  await act(() => client.invalidateQueries({ queryKey: ['workouts'] }))
  await settle()
  expect(screen.getByText('Example workout 0')).toBeInTheDocument()
  expect(screen.getByRole('alert')).toBeInTheDocument()

  answer(offset => answerLater(page(offset)))
  click('common.retry')
  await settle()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: i18n.t('workouts.loadMore') })).toBeEnabled()
})

it('still says that there are no workouts', async () => {
  answer(() => answerLater([]))
  renderPage()
  await settle()
  expect(screen.getByText(i18n.t('workouts.empty'))).toBeInTheDocument()
  expect(screen.queryByRole('button')).not.toBeInTheDocument()
})

it('reports a missing connection', async () => {
  onlineManager.setOnline(false)
  answer(failLater)
  renderPage()
  expect(await screen.findByRole('alert')).toBeInTheDocument()
})
