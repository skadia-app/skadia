import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { GpxFileBoundary } from '@/components/GpxFileBoundary'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { UserProvider } from '@/providers/UserProvider'
import { listRoutes } from '@/api/routes'
import { localGpxReader, mixed, previewFile } from '@/test/gpxPreview'
import RoutesPage from './RoutesPage'

vi.mock('@/api/routes', async original => ({
  ...(await original<typeof import('@/api/routes')>()),
  listRoutes: vi.fn(),
}))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})

function mount() {
  localGpxReader()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['me'], { user_id: 'example', locale: 'en', units: 'metric' })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/routes']}>
        <ToastProvider>
          <ModalProvider>
            <UserProvider>
              <GpxFileBoundary
                onUnavailable={() => {
                  throw new Error('Missing local receiver')
                }}
              >
                <RoutesPage />
              </GpxFileBoundary>
            </UserProvider>
          </ModalProvider>
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

it('opens a local file on an empty list, keeps its filters and accepts replacement in the same dialog', async () => {
  vi.mocked(listRoutes).mockResolvedValue({ routes: [], total: 0, offset: 0, limit: 50 })
  const client = mount()
  const filter = await screen.findByPlaceholderText(i18n.t('routesPage.filters.searchPlaceholder'))
  fireEvent.change(filter, { target: { value: 'query' } })
  const trigger = screen.getByRole('button', { name: i18n.t('gpx.import') })
  trigger.focus()
  const input = document.querySelector<HTMLInputElement>('input[type=file]')!
  const pick = vi.spyOn(input, 'click')
  fireEvent.click(trigger)
  expect(pick).toHaveBeenCalledOnce()
  fireEvent.change(input, { target: { files: [mixed] } })
  const dialog = await screen.findByRole('dialog', { name: i18n.t('gpx.title') })
  expect(dialog.contains(document.activeElement)).toBe(true)
  expect(dialog.querySelectorAll('polyline')).toHaveLength(3)
  expect(dialog.querySelector('circle title')?.textContent).toBe('<Stop>')
  expect(dialog.textContent).toContain(i18n.t('gpx.notice.latitude'))
  fireEvent.click(
    within(dialog).getByRole('button', { name: i18n.t('gpx.visible', { label: i18n.t('gpx.course', { number: 2 }) }) }),
  )
  expect(dialog.querySelectorAll('polyline')).toHaveLength(2)
  fireEvent.drop(dialog, { dataTransfer: { types: ['Files'], files: [previewFile('')] } })
  await within(dialog).findByRole('alert')
  expect(dialog.querySelectorAll('polyline')).toHaveLength(2)
  fireEvent.drop(dialog, {
    dataTransfer: { types: ['Files'], files: [previewFile('<wpt lat="0" lon="1"><name>Second</name></wpt>')] },
  })
  await within(dialog).findByText('Second', { selector: 'bdi' })
  expect(dialog.querySelectorAll('polyline')).toHaveLength(0)
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(document.activeElement).toBe(trigger)
  expect(await screen.findByDisplayValue('query')).toBeTruthy()
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map(q => q.state.data),
    ),
  ).not.toContain('Test ridge')
})

it('keeps the local drop target even if the route list fails', async () => {
  vi.mocked(listRoutes).mockRejectedValue(new Error('offline'))
  mount()
  const failed = await screen.findByText(i18n.t('routesPage.loadError'))
  fireEvent.drop(failed, { dataTransfer: { types: ['Files'], files: [mixed] } })
  await screen.findByRole('dialog', { name: i18n.t('gpx.title') })
  expect(screen.getByText(i18n.t('gpx.found', { count: 3 }))).toBeTruthy()
})
