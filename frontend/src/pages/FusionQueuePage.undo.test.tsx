import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from '@/api/client'
import type { GroupOverview } from '@/api/recordingGroups'
import { ToastContainer } from '@/components/Toast'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import { ActivityListHeader } from './activities/ActivityListControls'
import { useActivitiesListing } from './activities/useActivitiesListing'
import { decision, group, queueOf, recording, side } from './fusionQueue.test-support'
import FusionQueuePage from './FusionQueuePage'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const pairs = [
  decision(side(null, recording('activity-a', { title: 'First Ride' })), side(null, recording('activity-b'))),
  decision(side(null, recording('activity-c', { title: 'Second Ride' })), side(null, recording('activity-d'))),
]

/** The server: which pairs are dismissed, the groups, and what happens to the next request for a path. */
const stamp = '2026-03-04T05:06:07.123456Z'
let nextStamp = stamp
const dismissed = new Set<string>()
let groups: GroupOverview[] = []
const next = new Map<string, () => Promise<unknown>>()

async function serve(path: string, options?: { body?: unknown }): Promise<unknown> {
  const answer = answerOf(path, options?.body as { activity_id_a: string })
  const [key] = path.split('?')
  const intercept = next.get(key)
  next.delete(key)
  await intercept?.()
  return answer()
}

/** Reads see the state at the time of the request, writes take effect unless the request fails. */
function answerOf(path: string, body: { activity_id_a: string }): () => unknown {
  if (path === '/fusion-candidates/dismiss')
    return () => {
      if (dismissed.has(body.activity_id_a)) return null
      dismissed.add(body.activity_id_a)
      return { dismissed_at: nextStamp }
    }
  if (path === '/fusion-candidates/restore') return () => void dismissed.delete(body.activity_id_a)
  if (path.startsWith('/fusion-queue')) {
    const items = pairs.filter(pair => !dismissed.has(pair.pairs[0].activity_id_a))
    return () => queueOf(...items)
  }
  if (path.startsWith('/recording-groups')) {
    const current = groups
    return () => ({ groups: current, total: current.length })
  }
  if (path.startsWith('/activities?')) return () => ({ activities: [], next_cursor: null, total: 0 })
  return () => []
}

const fail = () => Promise.reject(new Error('offline'))
const requests = (path: string) =>
  vi
    .mocked(apiClient)
    .mock.calls.filter(([called]) => called === path)
    .map(([, options]) => options?.body)

function ActivityList() {
  return <ActivityListHeader listing={useActivitiesListing(() => {}, undefined)} />
}

async function renderQueue() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter initialEntries={['/workshop/fusion']}>
          <Link to="/activities">Leave</Link>
          <Link to="/workshop/fusion">Return</Link>
          <Routes>
            <Route path="/workshop/fusion" element={<FusionQueuePage />} />
            <Route path="/activities" element={<ActivityList />} />
          </Routes>
        </MemoryRouter>
        <ToastContainer />
      </ToastProvider>
    </QueryClientProvider>,
  )
  await screen.findByText('First Ride')
  return queryClient
}

const queueText = (key: string) => i18n.t(`workshopOperations.fusionQueue.${key}`)
const answers = (key: string) => screen.queryAllByRole('button', { name: queueText(key) })
const keepSeparate = (row = 0) => fireEvent.click(answers('dismiss')[row])
const undoButtons = () => screen.queryAllByRole('button', { name: i18n.t('common.undo') })
const retryRestore = () => screen.getByRole('button', { name: i18n.t('common.retry') })
const undo = () => {
  expect(undoButtons()).toHaveLength(1)
  fireEvent.click(undoButtons()[0])
}
const toasts = () => screen.queryAllByRole('alert').map(toast => toast.textContent)
const gone = (title: string) => waitFor(() => expect(screen.queryByText(title)).not.toBeInTheDocument())

describe('FusionQueuePage undo', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    dismissed.clear()
    nextStamp = stamp
    groups = []
    next.clear()
    vi.mocked(apiClient).mockImplementation(serve as typeof apiClient)
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('opens the pair again and renews the badge of the activity list', async () => {
    const queryClient = await renderQueue()
    keepSeparate()
    await gone('First Ride')
    expect(toasts()).toEqual([expect.stringContaining(queueText('toasts.dismissed'))])

    queryClient.setQueryData(['recording-groups-badge'], 1)
    undo()
    expect(await screen.findByText('First Ride')).toBeInTheDocument()
    expect(requests('/fusion-candidates/restore')).toEqual([
      { activity_id_a: 'activity-a', activity_id_b: 'activity-b', dismissed_at: stamp },
    ])
    for (const key of ['groupOnly', 'dismiss']) {
      expect(answers(key)).toHaveLength(2)
      for (const button of answers(key)) expect(button).toBeEnabled()
    }
    expect(queryClient.getQueryState(['recording-groups-badge'])?.isInvalidated).toBe(true)
    expect(toasts()).toEqual([])
  })

  it('does not undo another tab’s dismissal when the pair was already dismissed', async () => {
    await renderQueue()
    dismissed.add('activity-a')
    keepSeparate()
    await gone('First Ride')
    expect(undoButtons()).toHaveLength(0)
  })

  it('explains a newer decision without offering a stale retry', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    next.set('/fusion-candidates/restore', () => Promise.reject(new ApiError(409, 'changed')))
    undo()
    await screen.findByText(queueText('toasts.restoreFailedTitle'))
    expect(screen.getByText(i18n.t('recordingCards.changed'))).toBeInTheDocument()
    expect(undoButtons()).toHaveLength(0)
    expect(screen.queryByRole('button', { name: i18n.t('common.retry') })).toBeNull()
  })

  it.each(['return', 'saving'])('keeps the failed restore and the new undo separate (%s)', async order => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    let rejectUndo = () => {}
    let finishDismiss = () => {}
    next.set(
      '/fusion-candidates/restore',
      () =>
        new Promise<void>((_, reject) => {
          rejectUndo = () => reject(new Error('offline'))
        }),
    )
    if (order === 'return') {
      undo()
      fireEvent.click(screen.getByRole('link', { name: 'Leave' }))
      fireEvent.click(screen.getByRole('link', { name: 'Return' }))
      await screen.findByText('Second Ride')
      keepSeparate()
      await gone('Second Ride')
      rejectUndo()
    } else {
      next.set('/fusion-candidates/dismiss', () => new Promise<void>(resolve => (finishDismiss = resolve)))
      keepSeparate()
      undo()
      rejectUndo()
      await screen.findByText(queueText('toasts.restoreFailedTitle'))
      finishDismiss()
      await gone('Second Ride')
    }
    await screen.findByText(queueText('toasts.restoreFailedTitle'))
    expect(undoButtons()).toHaveLength(1)
    fireEvent.click(retryRestore())
    await screen.findByText('First Ride')
    expect([...dismissed]).toEqual(['activity-c'])
    undo()
    await screen.findByText('Second Ride')
    expect(dismissed.size).toBe(0)
  })

  it('keeps the new token when an earlier restore of the same pair loses its response', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    let loseResponse = () => {}
    next.set(
      '/fusion-candidates/restore',
      () =>
        new Promise<void>((_, reject) => {
          dismissed.delete('activity-a')
          loseResponse = () => reject(new Error('offline'))
        }),
    )
    undo()
    fireEvent.click(screen.getByRole('link', { name: 'Leave' }))
    fireEvent.click(screen.getByRole('link', { name: 'Return' }))
    await screen.findByText('First Ride')
    nextStamp = '2026-03-04T05:06:07.123457Z'
    keepSeparate()
    await gone('First Ride')
    loseResponse()
    await screen.findByText(queueText('toasts.restoreFailedTitle'))
    next.set('/fusion-candidates/restore', () => Promise.reject(new ApiError(409, 'changed')))
    fireEvent.click(retryRestore())
    await screen.findByText(i18n.t('recordingCards.changed'))
    undo()
    await screen.findByText('First Ride')
    expect(requests('/fusion-candidates/restore')).toEqual(
      [stamp, stamp, nextStamp].map(dismissed_at => ({
        activity_id_a: 'activity-a',
        activity_id_b: 'activity-b',
        dismissed_at,
      })),
    )
  })

  it('takes back only the last of two decisions', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    keepSeparate()
    await gone('Second Ride')
    expect(toasts()).toHaveLength(1)

    undo()
    expect(await screen.findByText('Second Ride')).toBeInTheDocument()
    expect(screen.queryByText('First Ride')).not.toBeInTheDocument()
    expect([...dismissed]).toEqual(['activity-a'])
  })

  it('stores a double click once and locks all rows until the list is reloaded', async () => {
    await renderQueue()
    let reload = () => {}
    next.set('/fusion-queue/cases', () => new Promise<void>(resolve => (reload = resolve)))
    const buttons = ['groupOnly', 'dismiss'].flatMap(answers)
    expect(buttons).toHaveLength(4)
    const [first] = answers('dismiss')
    fireEvent.click(first)
    fireEvent.click(first)
    for (const button of buttons) expect(button).toBeDisabled()
    await waitFor(() => expect(undoButtons()).toHaveLength(1))
    for (const button of buttons) expect(button).toBeDisabled()

    reload()
    await gone('First Ride')
    expect(requests('/fusion-candidates/dismiss')).toHaveLength(1)
    expect(toasts()).toHaveLength(1)
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
  })

  it('keeps a usable row when undo comes before the list is reloaded', async () => {
    await renderQueue()
    let reload = () => {}
    next.set('/fusion-queue/cases', () => new Promise<void>(resolve => (reload = resolve)))
    keepSeparate()
    await waitFor(() => expect(undoButtons()).toHaveLength(1))
    undo()
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
    // The outdated answer without the pair arrives last.
    await act(async () => reload())
    expect(screen.getByText('First Ride')).toBeInTheDocument()

    keepSeparate()
    await gone('First Ride')
  })

  it.each(['succeeds', 'fails'])('locks the rows until undo %s, also when it starts before the reload', async end => {
    await renderQueue()
    let reload = () => {}
    next.set('/fusion-queue/cases', () => new Promise<void>(resolve => (reload = resolve)))
    keepSeparate()
    await waitFor(() => expect(undoButtons()).toHaveLength(1))
    let finish = () => {}
    next.set(
      '/fusion-candidates/restore',
      () => new Promise<void>((resolve, reject) => (finish = end === 'fails' ? () => reject(new Error()) : resolve)),
    )
    undo()
    reload()
    await gone('First Ride')
    // The answer is saved and the list reloaded; only undo still runs.
    await act(async () => {})
    for (const key of ['groupOnly', 'dismiss']) expect(answers(key)[0]).toBeDisabled()
    keepSeparate()
    expect(requests('/fusion-candidates/dismiss')).toHaveLength(1)

    finish()
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
    expect(answers('dismiss')).toHaveLength(end === 'fails' ? 1 : 2)
    expect(undoButtons()).toHaveLength(0)
    if (end === 'fails') expect(retryRestore()).toBeEnabled()
  })

  it('does not offer stale answers after a failed reload and unlocks after retry', async () => {
    await renderQueue()
    next.set('/fusion-queue/cases', fail)
    keepSeparate()
    const retry = await screen.findByRole('button', { name: i18n.t('common.retry') })
    expect(answers('dismiss')).toHaveLength(0)
    fireEvent.click(retry)
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
  })

  it('offers a retry when undo failed', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    next.set('/fusion-candidates/restore', fail)
    undo()
    expect(await screen.findByText(queueText('toasts.restoreFailedTitle'))).toBeInTheDocument()
    expect(toasts()).toEqual([expect.stringContaining(queueText('toasts.restoreFailedMessage'))])
    expect(screen.queryByText('First Ride')).not.toBeInTheDocument()

    fireEvent.click(retryRestore())
    expect(await screen.findByText('First Ride')).toBeInTheDocument()
    expect(toasts()).toEqual([])
  })

  it('leaves a failed restore available after the next decision', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    next.set('/fusion-candidates/restore', fail)
    undo()
    await screen.findByText(queueText('toasts.restoreFailedTitle'))
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
    keepSeparate()
    await gone('Second Ride')
    expect(retryRestore()).toBeEnabled()
    expect(undoButtons()).toHaveLength(1)
  })

  it('offers undo for eight seconds and keeps the message about a failed undo', async () => {
    await renderQueue()
    // From here on time passes only where the test says so.
    vi.useFakeTimers()
    const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
    keepSeparate()
    await pass(100)
    expect(screen.queryByText('First Ride')).not.toBeInTheDocument()
    await pass(7700)
    expect(undoButtons()).toHaveLength(1)
    await pass(400)
    expect(undoButtons()).toHaveLength(0)

    next.set('/fusion-candidates/restore', fail)
    keepSeparate()
    await pass(100)
    undo()
    await pass(60_000)
    expect(toasts()).toEqual([expect.stringContaining(queueText('toasts.restoreFailedTitle'))])
    expect(retryRestore()).toBeEnabled()
  })

  it('still works after leaving the page', async () => {
    await renderQueue()
    keepSeparate()
    await gone('First Ride')
    fireEvent.click(screen.getByRole('link', { name: 'Leave' }))
    const badge = (count: number) => i18n.t('activities.page.fusionCandidates', { count, displayCount: String(count) })
    expect(await screen.findByText(badge(1))).toBeInTheDocument()

    undo()
    expect(await screen.findByText(badge(2))).toBeInTheDocument()
    expect([...dismissed]).toEqual([])
  })

  describe('with the button that reloads the page', () => {
    beforeEach(() => {
      vi.stubGlobal(
        'IntersectionObserver',
        class {
          observe() {}
          disconnect() {}
        },
      )
      groups = [group('group-1', recording('x1'))]
    })
    afterEach(() => {
      vi.unstubAllGlobals()
    })

    const reloadLists = async () =>
      fireEvent.click(
        await screen.findByRole('button', { name: i18n.t('workshopOperations.duplicateReview.refreshList') }),
      )
    const heading = () => screen.getByRole('heading', { name: new RegExp(queueText('gpsSimilarityPairs')) })
    const groupCards = () =>
      screen.queryAllByRole('button', { name: i18n.t('workshopOperations.duplicateReview.viewGroup') })

    it('shows the current pairs, their number and the current groups', async () => {
      const queryClient = await renderQueue()
      queryClient.setQueryData(['recording-groups-badge'], 2)
      await waitFor(() => expect(groupCards()).toHaveLength(1))
      expect(heading()).toHaveTextContent(/2$/)

      // Another tab grouped the first pair.
      dismissed.add('activity-a')
      groups = [...groups, group('group-2', recording('x2'))]
      await reloadLists()
      await gone('First Ride')
      expect(heading()).toHaveTextContent(/1$/)
      await waitFor(() => expect(groupCards()).toHaveLength(2))
      expect(queryClient.getQueryState(['recording-groups-badge'])?.isInvalidated).toBe(true)
    })

    it('is there without a group too', async () => {
      groups = []
      await renderQueue()
      expect(await screen.findByText(i18n.t('workshopOperations.duplicateReview.empty'))).toBeInTheDocument()

      dismissed.add('activity-a')
      groups = [group('group-1', recording('x1'))]
      await reloadLists()
      await gone('First Ride')
      await waitFor(() => expect(groupCards()).toHaveLength(1))
    })

    it('keeps the rows locked until the list shows the stored decision', async () => {
      await renderQueue()
      next.set('/fusion-queue/cases', () => new Promise<void>(() => {}))
      keepSeparate()
      await waitFor(() => expect(undoButtons()).toHaveLength(1))

      let reload = () => {}
      next.set('/fusion-queue/cases', () => new Promise<void>(resolve => (reload = resolve)))
      await reloadLists()
      await waitFor(() => expect(next.size).toBe(0))
      await act(async () => {})
      for (const button of answers('dismiss')) expect(button).toBeDisabled()

      reload()
      await gone('First Ride')
      await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
    })
  })

  it('offers no undo when the decision could not be stored', async () => {
    await renderQueue()
    next.set('/fusion-candidates/dismiss', fail)
    keepSeparate()
    await waitFor(() => expect(toasts()).toEqual([expect.stringContaining(queueText('toasts.dismissFailedTitle'))]))
    expect(undoButtons()).toHaveLength(0)
    expect(screen.getByText('First Ride')).toBeInTheDocument()
    await waitFor(() => expect(answers('dismiss')[0]).toBeEnabled())
  })
})
