import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import type { Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import IndoorAssignPanel from './IndoorAssignPanel'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const activities = [
  { id: 'swim', title: 'Morning laps', sport_type: 'swimming', started_at: '2025-01-02T10:00:00Z' },
  { id: 'lift', title: 'Leg day', sport_type: 'strength_training', started_at: '2025-01-01T10:00:00Z' },
]
const gym = { id: 'gym', name: 'Test gym', color: '#000000', lat: 1, lng: 2, activity_count: 0 } as Tag

const assignment = vi.fn()
const locate = vi.fn()
const listed = vi.fn()
const posts = () =>
  vi
    .mocked(apiClient)
    .mock.calls.filter(([, options]) => options?.method === 'POST')
    .map(([path, options]) => [path, options!.body])

async function renderPanel() {
  const onDragStateChange = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <IndoorAssignPanel
        locationTags={[gym]}
        onClose={vi.fn()}
        onPickLocation={vi.fn()}
        onDragStateChange={onDragStateChange}
      />
    </QueryClientProvider>,
  )
  await screen.findByText('Leg day')
  return { client, onDragStateChange }
}

const row = (title: string) => screen.getByText(title).closest('label')!
const checkbox = (title: string) => row(title).querySelector('input')!
const assignButton = () => screen.getByRole('button', { name: i18n.t('indoorAssign.assign') })

beforeEach(async () => {
  await i18n.changeLanguage('en')
  assignment.mockReset().mockResolvedValue(undefined)
  locate.mockReset().mockResolvedValue({})
  listed.mockReset().mockResolvedValue(activities)
  vi.mocked(apiClient)
    .mockReset()
    .mockImplementation(async <T,>(path: string) => {
      if (path.startsWith('/activities?')) return { activities: await listed() } as T
      if (path.endsWith('/assign-activities')) return assignment() as T
      return locate() as T
    })
})
afterEach(cleanup)

it('filters the activities without a location and selects what is shown', async () => {
  await renderPanel()
  const path = vi.mocked(apiClient).mock.calls[0][0]
  expect(path).toContain('has_gps=false')
  expect(path).toContain('has_location=false')
  fireEvent.change(screen.getByPlaceholderText(i18n.t('indoorAssign.searchPlaceholder')), { target: { value: 'LEG' } })
  expect(screen.queryByText('Morning laps')).toBeNull()
  fireEvent.click(screen.getByLabelText(i18n.t('indoorAssign.selectAll', { count: 1 })))
  fireEvent.change(screen.getByPlaceholderText(i18n.t('indoorAssign.searchPlaceholder')), { target: { value: '' } })
  expect(checkbox('Leg day').checked).toBe(true)
  expect(checkbox('Morning laps').checked).toBe(false)
  // Selected rows come first.
  expect(row('Leg day').compareDocumentPosition(row('Morning laps'))).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
  fireEvent.change(screen.getByDisplayValue(i18n.t('indoorAssign.allSports')), { target: { value: 'swimming' } })
  expect(screen.queryByText('Leg day')).toBeNull()
})

it('drags the row itself, or the whole selection if it is part of it', async () => {
  const { onDragStateChange } = await renderPanel()
  const drag = (title: string) => {
    const dataTransfer = { setData: vi.fn(), effectAllowed: '' }
    fireEvent.dragStart(row(title), { dataTransfer })
    expect(dataTransfer.effectAllowed).toBe('copy')
    expect(onDragStateChange).toHaveBeenLastCalledWith(true)
    fireEvent.dragEnd(row(title))
    expect(onDragStateChange).toHaveBeenLastCalledWith(false)
    const [type, ids] = dataTransfer.setData.mock.calls[0]
    expect(type).toBe('application/skadia-activities')
    return JSON.parse(ids)
  }
  expect(row('Leg day')).toHaveAttribute('draggable', 'true')
  expect(drag('Leg day')).toEqual(['lift'])
  fireEvent.click(checkbox('Morning laps'))
  expect(drag('Leg day')).toEqual(['lift'])
  fireEvent.click(checkbox('Leg day'))
  expect(drag('Leg day')).toEqual(['swim', 'lift'])
})

function choose(title: string) {
  fireEvent.click(checkbox(title))
  const location = screen.getByRole('combobox', { name: '' })
  fireEvent.change(location, { target: { value: 'gym' } })
  return location
}
const request = ['/tags/gym/assign-activities', { activity_ids: ['lift'] }]
const sync = ['/tags/gym/sync-location', undefined]

it('sends one assignment and keeps the selection after an error, which may follow a partial save', async () => {
  assignment.mockRejectedValueOnce(new Error('files not refreshed'))
  await renderPanel()
  expect(assignButton()).toBeDisabled()
  const location = choose('Leg day')
  const button = assignButton()
  fireEvent.click(button)
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('indoorAssign.assignFailed'))
  expect(checkbox('Leg day').checked).toBe(true)
  expect(posts()).toEqual([request, sync])
  fireEvent.click(assignButton())
  await waitFor(() => expect(checkbox('Leg day').checked).toBe(false))
  expect(location).toHaveValue('')
  expect(posts()).toEqual([request, sync, request, sync])
})

it('fails without a connection instead of waiting for one', async () => {
  assignment.mockRejectedValueOnce(new TypeError('network'))
  await renderPanel()
  choose('Leg day')
  onlineManager.setOnline(false)
  try {
    fireEvent.click(assignButton())
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('indoorAssign.assignFailed'))
    expect(assignButton()).toBeEnabled()
  } finally {
    onlineManager.setOnline(true)
  }
})

it('reads the list again once the activities have their position', async () => {
  let located!: () => void
  const { client } = await renderPanel()
  choose('Leg day')
  locate.mockReturnValueOnce(new Promise<void>(resolve => (located = resolve)))
  fireEvent.click(assignButton())
  await waitFor(() => expect(posts()).toEqual([request, sync]))
  await waitFor(() => expect(client.isFetching()).toBe(0))
  expect(screen.getByText('Leg day')).toBeInTheDocument()
  listed.mockResolvedValue([activities[0]])
  located()
  await waitFor(() => expect(screen.queryByText('Leg day')).toBeNull())
})

it('drops activities that have left the list from the selection', async () => {
  const { client, onDragStateChange } = await renderPanel()
  choose('Leg day')
  fireEvent.click(checkbox('Morning laps'))
  listed.mockResolvedValue([activities[0]])
  await client.invalidateQueries({ queryKey: ['unlocated-activities'] })
  await waitFor(() => expect(screen.queryByText('Leg day')).toBeNull())
  expect(screen.getByText(i18n.t('indoorAssign.selectedShort', { count: 1 }))).toBeInTheDocument()
  const dataTransfer = { setData: vi.fn() }
  fireEvent.dragStart(screen.getByTitle(i18n.t('indoorAssign.dragHandleReadyTitle')), { dataTransfer })
  expect(onDragStateChange).toHaveBeenCalledWith(true)
  expect(dataTransfer.setData).toHaveBeenCalledWith('application/skadia-activities', '["swim"]')
  fireEvent.click(assignButton())
  await waitFor(() => expect(posts()[0]).toEqual([request[0], { activity_ids: ['swim'] }]))
})

it('selects and clears only the rows the filters show', async () => {
  await renderPanel()
  const search = screen.getByPlaceholderText(i18n.t('indoorAssign.searchPlaceholder'))
  const all = (count: number) => screen.getByLabelText<HTMLInputElement>(i18n.t('indoorAssign.selectAll', { count }))
  fireEvent.click(checkbox('Morning laps'))
  expect(all(2).indeterminate).toBe(true)
  fireEvent.change(search, { target: { value: 'leg' } })
  expect(all(1)).not.toBeChecked()
  expect(all(1).indeterminate).toBe(false)
  fireEvent.click(all(1))
  expect(all(1)).toBeChecked()
  fireEvent.change(search, { target: { value: '' } })
  expect(all(2)).toBeChecked()
  fireEvent.change(search, { target: { value: 'leg' } })
  fireEvent.click(all(1))
  fireEvent.change(search, { target: { value: '' } })
  expect(checkbox('Leg day')).not.toBeChecked()
  expect(checkbox('Morning laps')).toBeChecked()
})

it('reports a failed load, also above an older list, and loads again', async () => {
  const { client } = await renderPanel()
  listed.mockRejectedValueOnce(new Error('offline'))
  await client.invalidateQueries({ queryKey: ['unlocated-activities'] })
  expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('tagsPage.activities.loadError'))
  expect(screen.getByText('Leg day')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())

  listed.mockRejectedValueOnce(new Error('offline'))
  void client.resetQueries({ queryKey: ['unlocated-activities'] })
  expect(await screen.findByRole('alert')).toBeInTheDocument()
  expect(screen.queryByText('Leg day')).toBeNull()
  expect(screen.queryByText(i18n.t('indoorAssign.empty'))).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
  expect(await screen.findByText('Leg day')).toBeInTheDocument()
})
