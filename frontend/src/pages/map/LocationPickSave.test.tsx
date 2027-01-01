import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { ToastProvider, useToast } from '@/lib/toast'
import { LocationDialogs } from './LocationDialogs'
import type { MapRef } from './mapRef'
import { useLocationTags } from './useLocationTags'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric', locale: 'de' }) }))

const canvas = document.createElement('canvas')
let mapClick: ((e: { lngLat: { lng: number; lat: number } }) => Promise<void>) | null = null
const map = {
  current: {
    getCanvas: () => canvas,
    on: (_type: string, handler: typeof mapClick) => {
      mapClick = handler
    },
    off: () => {
      mapClick = null
    },
    unproject: () => ({ lng: 1, lat: 2 }),
  },
} as unknown as MapRef

function MapTags() {
  const { toasts } = useToast()
  const tags = useLocationTags(map, 1, false)
  return (
    <>
      <button onClick={() => tags.indoor.onPickLocation('Home trail', '#22c55e', [])}>Pick</button>
      <LocationDialogs {...tags.dialogs} />
      {tags.selectedLocationTag && <div>Selected {tags.selectedLocationTag.id}</div>}
      {toasts.map(toast => (
        <div key={toast.id} data-testid="toast">
          {toast.title}: {toast.message}
        </div>
      ))}
    </>
  )
}

/** Answers each save in turn; an Error rejects it. */
function answerSaves(...answers: Array<Error | 'ok'>) {
  const bodies: Array<Record<string, unknown>> = []
  vi.mocked(apiClient).mockImplementation(async (path, init) => {
    if (path !== '/tags' || init?.method !== 'POST') return [] as never
    bodies.push(init.body as unknown as Record<string, unknown>)
    const answer = answers.shift()
    if (answer instanceof Error) throw answer
    return { id: 'new', ...bodies[bodies.length - 1] } as never
  })
  return bodies
}

function renderMap() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['tags'], [])
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MapTags />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

/** Creating always works; each assignment takes the next answer. */
function answerAssignments(...answers: Array<Error | 'ok' | Promise<unknown>>) {
  const calls = { created: 0, assigned: [] as unknown[], synced: 0 }
  vi.mocked(apiClient).mockImplementation(async (path, init) => {
    if (init?.method !== 'POST') return [] as never
    if (path === '/tags') {
      calls.created++
      return { id: 'new', ...(init.body as unknown as Record<string, unknown>) } as never
    }
    if (path === '/tags/new/assign-activities') {
      calls.assigned.push(init.body)
      const answer = answers.shift()
      if (answer instanceof Error) throw answer
      await answer
    }
    if (path === '/tags/new/sync-location') calls.synced++
    return {} as never
  })
  return calls
}

async function dropActivities(...ids: string[]) {
  const drop = new Event('drop', { cancelable: true })
  Object.defineProperty(drop, 'dataTransfer', { value: { getData: () => JSON.stringify(ids) } })
  await act(async () => void canvas.dispatchEvent(drop))
}

const create = () => screen.getByRole('button', { name: i18n.t('map.locationTags.createAndAssign') })
const nameField = () => screen.getByRole('textbox', { name: i18n.t('map.locationTags.locationNamePlaceholder') })

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.mocked(apiClient).mockReset()
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(cleanup)

it.each([
  ['map.locationMenu.tagConflict', new ApiError(409, 'exists')],
  ['map.locationMenu.tagError', new ApiError(500, 'broken')],
  ['map.locationMenu.tagUncertain', new TypeError('Failed to fetch')],
])('keeps the dropped location dialog open and says why (%s)', async (message, failure) => {
  const bodies = answerSaves(failure, 'ok')
  renderMap()
  const drop = new Event('drop', { cancelable: true })
  Object.defineProperty(drop, 'dataTransfer', { value: { getData: () => '[]' } })
  await act(async () => void canvas.dispatchEvent(drop))
  fireEvent.change(nameField(), { target: { value: 'Old quarry' } })

  await act(async () => void fireEvent.click(create()))

  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t(message))
  expect(nameField()).toHaveValue('Old quarry')

  fireEvent.click(create())
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  expect(bodies[1]).toEqual(bodies[0])
})

it('opens the dialog with the picked name when saving a map click fails', async () => {
  const bodies = answerSaves(new ApiError(500, 'broken'), 'ok')
  renderMap()
  fireEvent.click(screen.getByText('Pick'))

  await act(async () => mapClick!({ lngLat: { lng: 3, lat: 4 } }))

  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('map.locationMenu.tagError'))
  expect(nameField()).toHaveValue('Home trail')

  fireEvent.click(create())
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  expect(bodies[1]).toMatchObject({ name: 'Home trail', color: '#22c55e', lat: 4, lng: 3 })
})

it('creates the location once when it is confirmed twice', async () => {
  const bodies = answerSaves('ok', 'ok')
  renderMap()
  fireEvent.click(screen.getByText('Pick'))

  await act(async () => {
    const click = { lngLat: { lng: 3, lat: 4 } }
    await Promise.all([mapClick!(click), mapClick!(click)])
  })

  expect(bodies).toHaveLength(1)
})

it('says when the activities were not assigned and only retries that', async () => {
  const calls = answerAssignments(new ApiError(500, 'broken'), 'ok')
  renderMap()
  await dropActivities('a1', 'a2')
  fireEvent.change(nameField(), { target: { value: 'Old quarry' } })

  await act(async () => void fireEvent.click(create()))

  expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('map.locationMenu.tagUnassigned', { count: 2 }))
  expect(nameField()).toBeDisabled()
  // The server may have assigned some of them before it failed.
  expect(calls.synced).toBe(1)
  const retry = screen.getByRole('button', { name: i18n.t('common.retry') })
  expect(retry).toHaveFocus()

  fireEvent.click(retry)
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  expect(calls.created).toBe(1)
  expect(calls.assigned).toEqual([{ activity_ids: ['a1', 'a2'] }, { activity_ids: ['a1', 'a2'] }])
})

it.each([
  ['succeeds', null],
  ['fails', new ApiError(500, 'broken')],
])('leaves a location picked meanwhile alone when the earlier save %s', async (_outcome, failure) => {
  let answer!: () => void
  const saved = { id: 'new', name: 'Old quarry', color: '#22c55e', category: 'location', lat: 2, lng: 1 }
  let listed = false
  vi.mocked(apiClient).mockImplementation((path, init) => {
    if (path !== '/tags') return Promise.resolve([] as never)
    if (init?.method !== 'POST') {
      listed = true
      return Promise.resolve([saved] as never)
    }
    return new Promise((resolve, reject) => {
      answer = () => (failure ? reject(failure) : resolve(saved as never))
    })
  })
  renderMap()
  await dropActivities()
  fireEvent.change(nameField(), { target: { value: 'Old quarry' } })
  await act(async () => void fireEvent.click(create()))

  await dropActivities()

  // A dialog of its own: empty, ready, and without the other one's outcome.
  expect(nameField()).toHaveValue('')
  expect(nameField()).toBeEnabled()
  await act(async () => answer())
  expect(nameField()).toHaveValue('')
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  if (!failure) await waitFor(() => expect(listed).toBe(true))
  expect(screen.queryByText('Selected new')).toBeNull()
  if (failure) {
    expect(screen.getByTestId('toast')).toHaveTextContent(`Old quarry: ${i18n.t('map.locationMenu.tagError')}`)
  } else {
    expect(screen.queryByTestId('toast')).toBeNull()
  }
})

it('puts the focus back into the name field and names the close button', async () => {
  answerSaves(new ApiError(500, 'broken'))
  renderMap()
  await dropActivities()
  fireEvent.change(nameField(), { target: { value: 'Old quarry' } })
  create().focus()

  await act(async () => void fireEvent.click(create()))

  expect(nameField()).toHaveFocus()
  expect(screen.getByRole('button', { name: i18n.t('common.close') })).toBeEnabled()
})
