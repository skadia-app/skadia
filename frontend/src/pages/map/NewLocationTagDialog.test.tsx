import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from '@/api/client'
import type { Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { resetAuthSession, useAuthSessionRevision } from '@/lib/authSession'
import {
  EARTH_RADIUS_M,
  findNearbyLocationTags,
  LOCATION_TAG_MERGE_RADIUS_M,
  LOCATION_TAG_SUGGESTION_RADIUS_M,
} from '@/lib/geoUtils'
import { ToastProvider, useToast } from '@/lib/toast'
import { LocationDialogs } from './LocationDialogs'
import type { MapRef } from './mapRef'
import { useLocationTags } from './useLocationTags'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((accept, fail) => {
    resolve = accept
    reject = fail
  })
  return { promise, resolve, reject }
}

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric', locale: 'de' }) }))
vi.mock('@/lib/maplibre', () => ({
  Marker: class {
    constructor(private options: { element: HTMLElement }) {}
    setLngLat() {
      return this
    }
    addTo() {
      document.body.append(this.options.element)
      return this
    }
    on() {}
    remove() {
      this.options.element.remove()
    }
  },
}))

const point = { lat: 0, lng: -0.123456789 }
const oldTag = { ...point, id: 'existing', name: 'Existing', color: '#000000', activity_count: 0 } as Tag
const created = { ...oldTag, name: 'Crossing', id: 'new' }
const canvas = document.createElement('canvas')
const map = { current: { getCanvas: () => canvas } } as MapRef

function MapTags({ visible }: { visible: boolean }) {
  const tags = useLocationTags(map, 1, visible)
  return (
    <>
      <button onClick={() => tags.openNewTag(point)} disabled={tags.dialogOpen}>
        Open
      </button>
      <LocationDialogs {...tags.dialogs} />
      {tags.selectedLocationTag && <div>Detail {tags.selectedLocationTag.id}</div>}
    </>
  )
}

function Page({ visible }: { visible: boolean }) {
  const revision = useAuthSessionRevision()
  const { toasts } = useToast()
  return (
    <>
      <MapTags key={revision} visible={visible} />
      {toasts.map(toast => (
        <div key={toast.id}>{toast.title}</div>
      ))}
    </>
  )
}

function open({ initial = true, visible = false, tags = [oldTag] } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  if (initial) client.setQueryData(['tags'], tags)
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <Page visible={visible} />
      </ToastProvider>
    </QueryClientProvider>,
  )
  fireEvent.click(screen.getByText('Open'))
  return client
}

const confirm = () => screen.getByRole('button', { name: i18n.t('map.locationMenu.createTag') })
function enterName(value = ' Crossing ') {
  const name = screen.getByRole('textbox')
  fireEvent.change(name, { target: { value } })
  return name as HTMLInputElement
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.mocked(apiClient).mockReset()
})
afterEach(cleanup)

const at = (meters: number, name: string, id = name) => ({
  ...oldTag,
  lat: ((meters / EARTH_RADIUS_M) * 180) / Math.PI,
  name,
  id,
})

it('orders all pins within the radius by distance, name and ID and skips the dragged pin', () => {
  const tags = [
    at(200.01, 'Too far'),
    at(200, 'Suggested'),
    at(60.01, 'Far'),
    at(60, 'Edge'),
    at(1, 'A', 'b'),
    at(-1, 'A', 'a'),
    at(1, 'B'),
    oldTag,
    { ...oldTag, lat: null, id: 'other' },
  ]
  const ids = (radiusM: number, excludeId?: string) =>
    findNearbyLocationTags(point.lat, point.lng, tags, radiusM, excludeId).map(row => row.tag.id)
  const close = ['existing', 'a', 'b', 'B', 'Edge']
  expect(ids(LOCATION_TAG_MERGE_RADIUS_M)).toEqual(close)
  expect(ids(LOCATION_TAG_SUGGESTION_RADIUS_M)).toEqual([...close, 'Far', 'Suggested'])
  expect(ids(LOCATION_TAG_MERGE_RADIUS_M, oldTag.id)[0]).toBe('a')
})

it('suggests a pin 150 m away but none beyond the radius', () => {
  open({ tags: [at(150, 'Across the road'), at(250, 'Next village')] })
  expect(screen.getByText('Across the road')).toBeTruthy()
  expect(screen.queryByText('Next village')).toBeNull()
})

it('keeps the name when Escape dismisses the color picker', () => {
  open()
  const name = enterName()
  const swatch = screen.getByTitle('#f97316')
  swatch.focus()
  fireEvent.click(swatch)
  fireEvent.keyDown(swatch, { key: 'Escape' })
  expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
  expect(swatch).toHaveFocus()
  fireEvent.click(swatch)
  const hex = screen.getByPlaceholderText('#RRGGBB')
  hex.focus()
  fireEvent.keyDown(hex, { key: 'Escape' })
  expect(document.activeElement).toBe(swatch)
  expect(screen.getByRole('textbox')).toBe(name)
  expect(name.value).toBe(' Crossing ')
})

it('opens an existing tag with hidden pins or cancels without writing', () => {
  open()
  expect(screen.getByText('0.000000, -0.123457')).toBeTruthy()
  expect((confirm() as HTMLButtonElement).disabled).toBe(true)
  fireEvent.keyDown(enterName(), { key: 'Escape' })
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(screen.getByText('Open'))
  expect((screen.getByRole('textbox') as HTMLInputElement).value).toBe('')
  fireEvent.click(screen.getByRole('button', { name: /#3b82f6/i }))
  expect(screen.getByText(i18n.t('map.locationMenu.discardAndOpenTag'))).toBeTruthy()
  fireEvent.click(screen.getByText('Existing'))
  expect(screen.getByText('Detail existing')).toBeTruthy()
  expect(apiClient).not.toHaveBeenCalled()
})

it('posts exactly once, freezes the draft and keeps the confirmed tag through a failed reload', async () => {
  const post = deferred<Tag>()
  vi.mocked(apiClient).mockReturnValueOnce(post.promise).mockRejectedValueOnce(new Error('offline'))
  const client = open()
  const input = enterName('   ')
  expect((confirm() as HTMLButtonElement).disabled).toBe(true)
  enterName()
  fireEvent.click(screen.getByRole('button', { name: /#3b82f6/i }))
  fireEvent.click(confirm())
  expect(input.disabled).toBe(true)
  fireEvent.change(input, { target: { value: 'Changed' } })
  expect(input.value).toBe(' Crossing ')
  fireEvent.submit(input.form!)
  fireEvent.keyDown(input, { key: 'Escape' })
  fireEvent.click(screen.getByRole('dialog').firstElementChild!)
  fireEvent.click(screen.getByText(i18n.t('common.cancel')))
  fireEvent.click(screen.getByText('Existing'))
  expect(screen.getByRole('dialog')).toBeTruthy()
  expect(vi.mocked(apiClient).mock.calls).toEqual([
    ['/tags', { method: 'POST', body: { ...point, name: 'Crossing', color: '#3b82f6', text_color: '#ffffff' } }],
  ])
  await act(async () => post.resolve(created))
  await screen.findByText(i18n.t('map.locationMenu.tagCreated'))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(client.getQueryData(['tags'])).toEqual([oldTag, created])
  expect(vi.mocked(apiClient).mock.calls.slice(1)).toEqual([['/tags']])
})

it('cancels a background read before appending to a complete list', async () => {
  const prior = deferred<Tag[]>()
  const reload = deferred<Tag[]>()
  vi.mocked(apiClient)
    .mockReturnValueOnce(prior.promise)
    .mockResolvedValueOnce(created)
    .mockReturnValueOnce(reload.promise)
  const client = open()
  void client.invalidateQueries({ queryKey: ['tags'] })
  enterName()
  fireEvent.click(confirm())
  await screen.findByText(i18n.t('map.locationMenu.tagCreated'))
  await act(async () => prior.resolve([oldTag]))
  expect(client.getQueryData(['tags'])).toEqual([oldTag, created])
  await act(async () => reload.resolve([created, oldTag]))
  expect(client.getQueryData(['tags'])).toEqual([created, oldTag])
})

it('keeps the draft on a conflict, generic error and lost response, reloading only the list after ambiguity', async () => {
  vi.mocked(apiClient)
    .mockRejectedValueOnce(new ApiError(409, 'conflict'))
    .mockRejectedValueOnce(new ApiError(500, 'error'))
    .mockRejectedValueOnce(new TypeError('network'))
    .mockResolvedValueOnce([oldTag, created])
  open()
  const input = enterName('Existing')
  fireEvent.click(confirm())
  await screen.findByText(i18n.t('map.locationMenu.tagConflict'))
  expect(input.getAttribute('aria-invalid')).toBe('true')
  expect(input.value).toBe('Existing')
  enterName()
  expect(input.getAttribute('aria-invalid')).toBe('false')
  fireEvent.click(confirm())
  await screen.findByText(i18n.t('map.locationMenu.tagError'))
  fireEvent.click(confirm())
  await screen.findByText(i18n.t('map.locationMenu.tagUncertain'))
  await screen.findByText('Crossing')
  expect(input.value).toBe(' Crossing ')
  expect(vi.mocked(apiClient).mock.calls.map(([path, options]) => [path, options?.method])).toEqual([
    ['/tags', 'POST'],
    ['/tags', 'POST'],
    ['/tags', 'POST'],
    ['/tags', undefined],
  ])
})

it('shows confirmed pins without treating them as a complete list, ignores an older read and supports retry', async () => {
  const old = deferred<Tag[]>()
  const next = deferred<Tag[]>()
  vi.mocked(apiClient)
    .mockReturnValueOnce(old.promise)
    .mockResolvedValueOnce(created)
    .mockReturnValueOnce(next.promise)
    .mockResolvedValueOnce([created, oldTag])
  const client = open({ initial: false, visible: true })
  const pins = () => document.querySelectorAll('[data-tag-id="new"]')
  enterName()
  fireEvent.click(confirm())
  await waitFor(() => expect(pins()).toHaveLength(1))
  expect(screen.getByText(i18n.t('tagsPage.loading'))).toBeTruthy()
  await act(async () => old.resolve([oldTag]))
  expect(client.getQueryData(['tags'])).toBeUndefined()
  await act(async () => next.reject(new Error('offline')))
  await screen.findByText(i18n.t('map.locationMenu.tagsLoadError'))
  expect(pins()).toHaveLength(1)
  fireEvent.click(screen.getByText(i18n.t('common.retry')))
  await waitFor(() => expect(document.querySelector('[data-tag-id="existing"]')).toBeTruthy())
  expect(pins()).toHaveLength(1)
  const onDown = vi.fn()
  document.body.addEventListener('mousedown', onDown)
  try {
    fireEvent.mouseDown(pins()[0], { button: 2 })
    expect(onDown).not.toHaveBeenCalled()
    fireEvent.mouseDown(pins()[0], { button: 0 })
    expect(onDown).toHaveBeenCalledOnce()
  } finally {
    document.body.removeEventListener('mousedown', onDown)
  }
})

it('ignores a successful response from an ended session, including its toast', async () => {
  const post = deferred<Tag>()
  vi.mocked(apiClient).mockReturnValueOnce(post.promise)
  const client = open()
  enterName()
  fireEvent.click(confirm())
  act(() => resetAuthSession())
  expect(screen.queryByRole('dialog')).toBeNull()
  await act(async () => post.resolve(created))
  expect(client.getQueryData(['tags'])).toEqual([oldTag])
  expect(screen.queryByText(i18n.t('map.locationMenu.tagCreated'))).toBeNull()
  expect(apiClient).toHaveBeenCalledOnce()
})
