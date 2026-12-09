import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { GeoStorage } from '@/api/geodata'
import { i18n } from '@/i18n/i18n'
import UnassignedDataPanel, { areaPrefillFor } from './UnassignedDataPanel'
import { BACKEND_CLEANUP_ERROR_CODES, storageWithCleanup } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  cleanup: vi.fn(),
  cleanupIntermediate: vi.fn(),
  withdraw: vi.fn(),
  withdrawIntermediate: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  requestGeodataCleanup: mocks.cleanup,
  requestGeodataIntermediateCleanup: mocks.cleanupIntermediate,
  withdrawGeodataCleanup: mocks.withdraw,
  withdrawGeodataIntermediateCleanup: mocks.withdrawIntermediate,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

let queryClient: QueryClient

function wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
}

function renderPanel(storage: GeoStorage = storageWithCleanup(), canCreateArea = true) {
  const onCreateArea = vi.fn()
  render(
    <UnassignedDataPanel storage={storage} maxSqDeg={25} canCreateArea={canCreateArea} onCreateArea={onCreateArea} />,
    { wrapper },
  )
  return { onCreateArea }
}

function groupItem(text: RegExp) {
  return screen.getByText(text).closest('li') as HTMLElement
}

describe('areaPrefillFor', () => {
  const group = storageWithCleanup().unassigned?.[0].groups ?? []

  it('takes a valid extent as it is and cuts a larger one around its centre', () => {
    expect(areaPrefillFor('routing_tile', group[0], 25)).toEqual({ bbox: group[0].bbox, clamped: false })
    const large = areaPrefillFor('routing_tile', group[1], 25)
    expect(large?.clamped).toBe(true)
    expect(large?.bbox).toEqual({ min_lon: 1.875, min_lat: 50, max_lon: 8.125, max_lat: 54 })
  })

  it('offers no area for the global landmark data', () => {
    expect(areaPrefillFor('routing_landmarks', group[0], 25)).toBeNull()
  })
})

describe('UnassignedDataPanel', () => {
  beforeEach(() => {
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    mocks.cleanup.mockReset()
    mocks.cleanup.mockResolvedValue({ requested: 4 })
    mocks.cleanupIntermediate.mockReset()
    mocks.cleanupIntermediate.mockResolvedValue({ kind: 'dem_source', count: 618, bytes: 20 * 1024 ** 3 })
    mocks.withdraw.mockReset()
    mocks.withdraw.mockImplementation(async (_kind: string, cells: string[]) => ({ withdrawn: cells.length }))
    mocks.withdrawIntermediate.mockReset()
    mocks.withdrawIntermediate.mockResolvedValue({ kind: 'source', withdrawn: true })
    mocks.addToast.mockReset()
  })

  it('lists the groups per kind with size, extent, cells and the adopted marker', () => {
    renderPanel()
    expect(screen.getByRole('heading', { name: 'Routing-Kacheln' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Höhendaten-Zellen' })).toBeInTheDocument()
    const first = groupItem(/4 Zellen · 400 MB/)
    expect(within(first).getByText(/10° bis 12° Länge, 46° bis 48° Breite/)).toBeInTheDocument()
    expect(within(first).getByText('46_10, 46_11, 47_10, 47_11')).toBeInTheDocument()
    expect(within(first).getByText('vor Einführung der Gebiete vorhanden')).toBeInTheDocument()
    const second = groupItem(/2 Zellen · 2 GB/)
    expect(within(second).queryByText('vor Einführung der Gebiete vorhanden')).not.toBeInTheDocument()
  })

  it('shortens a long cell list', () => {
    const cells = Array.from({ length: 9 }, (_, i) => `47_${i}`)
    renderPanel(
      storageWithCleanup({
        unassigned: [
          {
            kind: 'coverage_tile',
            groups: [
              { cells, bytes: 1024 ** 2, adopted: false, bbox: { min_lon: 0, min_lat: 47, max_lon: 9, max_lat: 48 } },
            ],
          },
        ],
      }),
    )
    expect(screen.getByText('47_0, 47_1, 47_2, 47_3, 47_4, 47_5 und 3 weitere')).toBeInTheDocument()
  })

  it('opens the area dialog with the extent of a group, cut with a hint when too large', async () => {
    const { onCreateArea } = renderPanel()
    const first = groupItem(/4 Zellen · 400 MB/)
    expect(within(first).queryByText(/Zu groß für ein Gebiet/)).not.toBeInTheDocument()
    await userEvent.click(within(first).getByRole('button', { name: 'Gebiet hier anlegen …' }))
    expect(onCreateArea).toHaveBeenLastCalledWith({ min_lon: 10, min_lat: 46, max_lon: 12, max_lat: 48 }, false)

    const second = groupItem(/2 Zellen · 2 GB/)
    expect(within(second).getByText(/Zu groß für ein Gebiet/)).toBeInTheDocument()
    await userEvent.click(within(second).getByRole('button', { name: 'Gebiet hier anlegen …' }))
    expect(onCreateArea).toHaveBeenLastCalledWith({ min_lon: 1.875, min_lat: 50, max_lon: 8.125, max_lat: 54 }, true)
  })

  it('disables creating an area while areas cannot be added', () => {
    renderPanel(storageWithCleanup(), false)
    for (const b of screen.getAllByRole('button', { name: 'Gebiet hier anlegen …' })) expect(b).toBeDisabled()
  })

  it('preselects nothing: a delete starts only from its own dialog, which names count, size and cells', async () => {
    renderPanel()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Routing-Kacheln löschen: 4 Zellen' }))
    expect(mocks.cleanup).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByRole('heading', { name: 'Routing-Kacheln löschen?' })).toBeInTheDocument()
    expect(within(dialog).getByText(/4 Zellen \(400 MB\) werden im nächsten Lauf gelöscht/)).toBeInTheDocument()
    expect(within(dialog).getByText('46_10, 46_11, 47_10, 47_11')).toBeInTheDocument()
    expect(within(dialog).queryByText(/Höhenkorrektur/)).not.toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Löschen' }))
    await waitFor(() =>
      expect(mocks.cleanup).toHaveBeenCalledWith('routing_tile', ['46_10', '46_11', '47_10', '47_11']),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'info', title: 'Löschen angefordert. Es geschieht im nächsten Lauf.' }),
    )
  })

  it('warns before deleting elevation cells that elevation correction uses them everywhere', async () => {
    renderPanel()
    await userEvent.click(screen.getByRole('button', { name: 'Höhendaten-Zellen löschen: 1 Zelle' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/1 Zelle \(25 MB\) wird im nächsten Lauf gelöscht/)).toBeInTheDocument()
    expect(within(dialog).getByText(/Die Höhenkorrektur nutzt Höhendaten überall/)).toBeInTheDocument()
  })

  it('names the refused cell and reloads the list when the cell is needed again', async () => {
    mocks.cleanup.mockRejectedValue(
      new ApiError(422, '{}', { error: 'desired', message: 'x', details: { cell: '47_11' } }),
    )
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    renderPanel()
    await userEvent.click(screen.getByRole('button', { name: 'Routing-Kacheln löschen: 4 Zellen' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Löschen' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Die Zelle 47_11 braucht inzwischen ein Gebiet und wird nicht gelöscht.',
    )
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['geodata-storage'] })
  })

  it('has a text naming the cell for every cleanup error code', () => {
    for (const code of BACKEND_CLEANUP_ERROR_CODES) {
      for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
        const text = i18n.t(`geodata.cleanup.errors.${code}`, { lng, cell: 'N47E011' })
        expect(text, `${lng} ${code}`).toContain('N47E011')
      }
    }
  })

  it('lists intermediate files with their purpose and deletes only deletable kinds', async () => {
    renderPanel()
    const heading = screen.getByRole('heading', { name: 'Zwischendateien' })
    const list = heading.parentElement as HTMLElement
    // Kinds without files are left out.
    expect(within(list).queryByText(/Gefilterte Kartendateien/)).not.toBeInTheDocument()
    const part = groupItem(/Unvollständige Downloads/)
    expect(within(part).getByText(/Downloads, die gerade laufen/)).toBeInTheDocument()
    expect(within(part).queryByRole('button')).not.toBeInTheDocument()

    const dem = groupItem(/Quelldateien der Höhendaten/)
    expect(within(dem).getByText(/618 Dateien · 20 GB/)).toBeInTheDocument()
    await userEvent.click(within(dem).getByRole('button', { name: 'Quelldateien der Höhendaten löschen' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('618 Dateien (20 GB) werden im nächsten Lauf gelöscht.')).toBeInTheDocument()
    expect(within(dialog).getByText(/nicht erneut in die Datenbank importieren/)).toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Löschen' }))
    await waitFor(() =>
      expect(mocks.cleanupIntermediate).toHaveBeenCalledWith('dem_source', { count: 618, bytes: 20 * 1024 ** 3 }),
    )
  })

  it('marks a group whose deletion is requested and offers to withdraw it instead of deleting again', async () => {
    const storage = storageWithCleanup()
    const group = storage.unassigned?.[0].groups[0]
    if (!group) throw new Error('fixture')
    group.cleanup_requested = [...group.cells]
    group.cleanup_requested_at = '2026-12-09T03:12:00Z'
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    renderPanel(storage)
    const item = groupItem(/4 Zellen · 400 MB/)
    expect(
      within(item).getByText(/Löschung angefragt \(.+\); der nächste Lauf löscht diese Zellen/),
    ).toBeInTheDocument()
    expect(within(item).getByRole('button', { name: 'Routing-Kacheln löschen: 4 Zellen' })).toBeDisabled()
    await userEvent.click(
      within(item).getByRole('button', { name: 'Routing-Kacheln: Löschen von 4 Zellen zurücknehmen' }),
    )
    await waitFor(() => expect(mocks.withdraw).toHaveBeenCalledWith('routing_tile', group.cells))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'info', title: 'Löschen zurückgenommen.' }),
      ),
    )
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['geodata-storage'] })
    // Groups without a request show neither the marker nor the withdraw action.
    const other = groupItem(/2 Zellen · 2 GB/)
    expect(within(other).queryByText(/Löschung angefragt/)).not.toBeInTheDocument()
    expect(within(other).queryByRole('button', { name: /zurücknehmen/ })).not.toBeInTheDocument()
  })

  it('names the requested cells of a partly requested group and withdraws only those', async () => {
    const storage = storageWithCleanup()
    const group = storage.unassigned?.[0].groups[0]
    if (!group) throw new Error('fixture')
    group.cleanup_requested = ['46_10']
    group.cleanup_requested_at = '2026-12-09T03:12:00Z'
    renderPanel(storage)
    const item = groupItem(/4 Zellen · 400 MB/)
    expect(within(item).getByText(/Löschung für 1 von 4 Zellen angefragt/)).toBeInTheDocument()
    expect(within(item).getByText('46_10')).toBeInTheDocument()
    expect(within(item).getByRole('button', { name: 'Routing-Kacheln löschen: 4 Zellen' })).toBeEnabled()
    await userEvent.click(
      within(item).getByRole('button', { name: 'Routing-Kacheln: Löschen von 1 Zelle zurücknehmen' }),
    )
    await waitFor(() => expect(mocks.withdraw).toHaveBeenCalledWith('routing_tile', ['46_10']))
  })

  it('says when nothing or only part was taken back, since a run deleted it meanwhile', async () => {
    const storage = storageWithCleanup()
    const group = storage.unassigned?.[0].groups[0]
    if (!group) throw new Error('fixture')
    group.cleanup_requested = [...group.cells]
    group.cleanup_requested_at = '2026-12-09T03:12:00Z'
    mocks.withdraw.mockResolvedValueOnce({ withdrawn: 0 }).mockResolvedValueOnce({ withdrawn: 3 })
    renderPanel(storage)
    const button = screen.getByRole('button', { name: 'Routing-Kacheln: Löschen von 4 Zellen zurücknehmen' })
    await userEvent.click(button)
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'warning',
        title: 'Nichts zurückgenommen: Die Löschung war schon ausgeführt oder nicht mehr angefragt.',
      }),
    )
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'warning',
        title: 'Löschen für 3 von 4 Zellen zurückgenommen. Die übrigen waren schon gelöscht oder nicht mehr angefragt.',
      }),
    )
    expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ title: 'Löschen zurückgenommen.' }))
  })

  it('says when a requested intermediate deletion was no longer pending', async () => {
    mocks.withdrawIntermediate.mockResolvedValue({ kind: 'source', withdrawn: false })
    const storage = storageWithCleanup({
      intermediate: [
        {
          kind: 'source',
          count: 2,
          bytes: 900 * 1024 ** 2,
          deletable: true,
          cleanup_request: { requested_at: '2026-12-09T03:12:00Z', count: 2, bytes: 900 * 1024 ** 2 },
        },
      ],
    })
    renderPanel(storage)
    await userEvent.click(screen.getByRole('button', { name: 'Kartendateien ohne Gebiet: Löschen zurücknehmen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'warning', title: expect.stringMatching(/^Nichts zurückgenommen/) }),
      ),
    )
  })

  it('keeps the withdraw button locked until the storage is reloaded', async () => {
    const storage = storageWithCleanup()
    const group = storage.unassigned?.[0].groups[0]
    if (!group) throw new Error('fixture')
    group.cleanup_requested = [...group.cells]
    group.cleanup_requested_at = '2026-12-09T03:12:00Z'
    let finishReload!: () => void
    vi.spyOn(queryClient, 'invalidateQueries').mockImplementation(
      () =>
        new Promise<void>(resolve => {
          finishReload = resolve
        }),
    )
    renderPanel(storage)
    const button = screen.getByRole('button', { name: 'Routing-Kacheln: Löschen von 4 Zellen zurücknehmen' })
    await userEvent.click(button)
    await waitFor(() => expect(mocks.withdraw).toHaveBeenCalledTimes(1))
    expect(button).toBeDisabled()
    expect(mocks.addToast).not.toHaveBeenCalled()
    finishReload()
    await waitFor(() => expect(button).toBeEnabled())
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: 'Löschen zurückgenommen.' })
  })

  it('reports a withdrawal the server refused', async () => {
    mocks.withdraw.mockRejectedValue(new ApiError(409, '{}', { error: 'adoption_pending', message: 'x' }))
    const storage = storageWithCleanup()
    const group = storage.unassigned?.[0].groups[0]
    if (!group) throw new Error('fixture')
    group.cleanup_requested = [...group.cells]
    group.cleanup_requested_at = '2026-12-09T03:12:00Z'
    renderPanel(storage)
    await userEvent.click(screen.getByRole('button', { name: 'Routing-Kacheln: Löschen von 4 Zellen zurücknehmen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Löschen konnte nicht zurückgenommen werden',
          message: expect.stringContaining('Die vorhandenen Geodaten werden noch übernommen'),
          duration: 0,
        }),
      ),
    )
  })

  it('marks requested intermediate files with the confirmed figures, also once they are gone', async () => {
    const storage = storageWithCleanup({
      intermediate: [
        {
          kind: 'source',
          count: 2,
          bytes: 900 * 1024 ** 2,
          deletable: true,
          cleanup_request: { requested_at: '2026-12-09T03:12:00Z', count: 1, bytes: 700 * 1024 ** 2 },
        },
        {
          kind: 'filtered',
          count: 0,
          bytes: 0,
          deletable: true,
          cleanup_request: { requested_at: '2026-12-09T03:12:00Z', count: 3, bytes: 300 * 1024 ** 2 },
        },
        { kind: 'dem_source', count: 618, bytes: 20 * 1024 ** 3, deletable: true, cleanup_request: null },
      ],
    })
    renderPanel(storage)
    const source = groupItem(/Kartendateien ohne Gebiet/)
    expect(
      within(source).getByText(/Löschung angefragt \(.+\) für 1 Datei \(700 MB\); der nächste Lauf löscht nur diese/),
    ).toBeInTheDocument()
    expect(within(source).getByRole('button', { name: 'Kartendateien ohne Gebiet löschen' })).toBeDisabled()
    const filtered = groupItem(/Gefilterte Kartendateien/)
    expect(within(filtered).getByText(/für 3 Dateien \(300 MB\)/)).toBeInTheDocument()
    const dem = groupItem(/Quelldateien der Höhendaten/)
    expect(within(dem).queryByText(/Löschung angefragt/)).not.toBeInTheDocument()
    expect(within(dem).getByRole('button', { name: 'Quelldateien der Höhendaten löschen' })).toBeEnabled()
    await userEvent.click(
      within(source).getByRole('button', { name: 'Kartendateien ohne Gebiet: Löschen zurücknehmen' }),
    )
    await waitFor(() => expect(mocks.withdrawIntermediate).toHaveBeenCalledWith('source'))
  })

  it('shows changed intermediate files and confirms the new figures on the next click', async () => {
    mocks.cleanupIntermediate.mockRejectedValueOnce(
      new ApiError(409, '{}', {
        error: 'listing_changed',
        message: 'x',
        details: { kind: 'dem_source', count: 620, bytes: 21 * 1024 ** 3 },
      }),
    )
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    renderPanel()
    await userEvent.click(screen.getByRole('button', { name: 'Quelldateien der Höhendaten löschen' }))
    const dialog = screen.getByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Löschen' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Die Dateien haben sich geändert: Jetzt sind es 620 Dateien (21 GB). Bestätige erneut, um sie zu löschen.',
    )
    expect(within(dialog).getByText('620 Dateien (21 GB) werden im nächsten Lauf gelöscht.')).toBeInTheDocument()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['geodata-storage'] })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Löschen' }))
    await waitFor(() =>
      expect(mocks.cleanupIntermediate).toHaveBeenLastCalledWith('dem_source', { count: 620, bytes: 21 * 1024 ** 3 }),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('says when the intermediate files are gone and offers no further confirmation', async () => {
    mocks.cleanupIntermediate.mockRejectedValueOnce(
      new ApiError(422, '{}', {
        error: 'nothing_to_delete',
        message: 'x',
        details: { kind: 'dem_source', count: 0, bytes: 0 },
      }),
    )
    renderPanel()
    await userEvent.click(screen.getByRole('button', { name: 'Quelldateien der Höhendaten löschen' }))
    const dialog = screen.getByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Löschen' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Es gibt keine Dateien dieser Art mehr. Die Liste wird neu geladen.',
    )
    expect(within(dialog).getByRole('button', { name: 'Löschen' })).toBeDisabled()
  })

  it('says when there is nothing without an area', () => {
    renderPanel(storageWithCleanup({ unassigned: [], intermediate: [] }))
    expect(screen.getByText('Alle Zellen gehören zu einem Gebiet.')).toBeInTheDocument()
    expect(screen.getByText('Keine Zwischendateien vorhanden.')).toBeInTheDocument()
  })

  it('has a label and a purpose for every intermediate kind in every locale', () => {
    const kinds = [
      'source',
      'filtered',
      'extract',
      'part',
      'patched',
      'segment_build',
      'landmark_checkpoint',
      'tile_temp',
      'dem_source',
    ]
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      for (const k of kinds) {
        expect(i18n.exists(`geodata.cleanup.intermediate.${k}.label`, { lng }), `${lng} ${k}`).toBe(true)
        expect(i18n.exists(`geodata.cleanup.intermediate.${k}.purpose`, { lng }), `${lng} ${k}`).toBe(true)
      }
    }
  })
})
