import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { assignRouteSports, listRoutes, type PlannedRoute } from '@/api/routes'
import { i18n } from '@/i18n/i18n'
import { OpenSportRoutes } from './OpenSportRoutes'

const addToast = vi.hoisted(() => vi.fn())
vi.mock('@/api/routes', () => ({ listRoutes: vi.fn(), assignRouteSports: vi.fn() }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/lib/useUnitFormatters', () => ({
  useUnitFormatters: () => ({ formatDistance: (m: number) => `${m / 1000} km` }),
}))

const route = (id: string) =>
  ({ id, name: `Route ${id}`, sport_type: 'unknown', total_distance_m: 12_000 }) as unknown as PlannedRoute

function mockRoutes(ids: string[], total = ids.length) {
  vi.mocked(listRoutes).mockResolvedValue({ routes: ids.map(route), total, limit: 200, offset: 0 })
}

async function openDialog() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <OpenSportRoutes />
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByRole('button', { name: 'Sportart wählen' }))
  return within(await screen.findByRole('dialog'))
}

describe('OpenSportRoutes', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('de')
  })

  it('stays hidden when every route has a sport', async () => {
    mockRoutes([])
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <OpenSportRoutes />
      </QueryClientProvider>,
    )
    await waitFor(() =>
      expect(listRoutes).toHaveBeenCalledWith(expect.objectContaining({ sport_predicates: 'unknown' })),
    )
    expect(container).toBeEmptyDOMElement()
  })

  it('applies the shared sport, keeps exceptions and leaves open routes out', async () => {
    mockRoutes(['a', 'b', 'c'])
    vi.mocked(assignRouteSports).mockResolvedValue({ assigned_route_ids: ['a', 'b'] })
    const dialog = await openDialog()
    expect(dialog.getByRole('button', { name: '0 Routen speichern' })).toBeDisabled()

    fireEvent.change(dialog.getByLabelText('Sportart für alle'), { target: { value: 'hiking:' } })
    fireEvent.change(dialog.getByLabelText('Sportart für Route b'), { target: { value: 'cycling:mountain' } })
    fireEvent.change(dialog.getByLabelText('Sportart für Route c'), { target: { value: 'open' } })
    fireEvent.click(dialog.getByRole('button', { name: '2 Routen speichern' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(vi.mocked(assignRouteSports).mock.calls[0][0]).toEqual([
      { route_id: 'a', sport_type: 'hiking', sub_type: null },
      { route_id: 'b', sport_type: 'cycling', sub_type: 'mountain' },
    ])
    expect(addToast).toHaveBeenCalledWith({ type: 'success', title: 'Sportart für 2 Routen gespeichert' })
  })

  it('keeps the choices when saving fails and names the remaining routes', async () => {
    mockRoutes(['a'], 5)
    vi.mocked(assignRouteSports).mockRejectedValue(new Error('offline'))
    const dialog = await openDialog()
    expect(dialog.getByText(/ersten 1 von 5 Routen/)).toBeInTheDocument()

    fireEvent.change(dialog.getByLabelText('Sportart für alle'), { target: { value: 'hiking:' } })
    fireEvent.click(dialog.getByRole('button', { name: '1 Route speichern' }))

    expect(await dialog.findByRole('alert')).toHaveTextContent('konnten nicht gespeichert werden')
    expect(dialog.getByLabelText('Sportart für alle')).toHaveValue('hiking:')
  })
})
