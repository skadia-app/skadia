import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { GeoAdminAreaRequest, GeoAdminAreaRequests } from '@/api/geodata'
import { i18n } from '@/i18n/i18n'
import AreaRequestsAdmin from './AreaRequestsAdmin'
import { makeAdminRequest, makeArea } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  approve: vi.fn(),
  decline: vi.fn(),
  settings: vi.fn(),
  putSettings: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchAdminGeoAreaRequests: mocks.list,
  approveGeoAreaRequest: mocks.approve,
  declineGeoAreaRequest: mocks.decline,
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: mocks.settings,
  putAdminSettings: mocks.putSettings,
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

const AREAS = [makeArea({ id: 'luxembourg', label: 'Luxemburg', region_id: 'luxembourg', kind: 'catalog' })]

function renderAdmin(props: { canApprove?: boolean; areas?: typeof AREAS } = {}) {
  const onApprove = vi.fn()
  render(
    <AreaRequestsAdmin areas={props.areas ?? AREAS} canApprove={props.canApprove ?? true} onApprove={onApprove} />,
    {
      wrapper,
    },
  )
  return { onApprove }
}

/** One page of the admin list; `next` is the cursor of the following page. */
function page(requests: GeoAdminAreaRequest[], next: string | null = null): GeoAdminAreaRequests {
  return { requests, next_cursor: next }
}

function settingsWith(value: string, locked = false) {
  return { geodata: { requests_enabled: { value, source: value === 'true' ? 'db' : 'default', locked } } }
}

describe('AreaRequestsAdmin', () => {
  beforeEach(() => {
    mocks.list.mockReset()
    mocks.list.mockResolvedValue(page([]))
    mocks.approve.mockReset()
    mocks.approve.mockResolvedValue({})
    mocks.decline.mockReset()
    mocks.decline.mockResolvedValue({})
    mocks.settings.mockReset()
    mocks.settings.mockResolvedValue(settingsWith('false'))
    mocks.putSettings.mockReset()
    mocks.putSettings.mockResolvedValue({ status: 'ok', changed: [] })
    mocks.addToast.mockReset()
  })

  describe('requests switch', () => {
    it('shows the setting off by default and switches it on', async () => {
      renderAdmin()
      const toggle = await screen.findByRole('switch', { name: 'Nutzer dürfen Gebiete anfragen' })
      await waitFor(() => expect(toggle).toBeEnabled())
      expect(toggle).toHaveAttribute('aria-checked', 'false')
      await userEvent.click(toggle)
      await waitFor(() => expect(mocks.putSettings).toHaveBeenCalledWith({ 'geodata.requests_enabled': 'true' }))
    })

    it('switches it off again', async () => {
      mocks.settings.mockResolvedValue(settingsWith('true'))
      renderAdmin()
      const toggle = await screen.findByRole('switch', { name: 'Nutzer dürfen Gebiete anfragen' })
      await waitFor(() => expect(toggle).toHaveAttribute('aria-checked', 'true'))
      await userEvent.click(toggle)
      await waitFor(() => expect(mocks.putSettings).toHaveBeenCalledWith({ 'geodata.requests_enabled': 'false' }))
    })

    it('cannot be changed while the setting is locked by the environment', async () => {
      mocks.settings.mockResolvedValue(settingsWith('true', true))
      renderAdmin()
      const toggle = await screen.findByRole('switch', { name: 'Nutzer dürfen Gebiete anfragen' })
      await waitFor(() => expect(toggle).toHaveAttribute('aria-checked', 'true'))
      expect(toggle).toBeDisabled()
    })

    it('reports a setting that could not be saved', async () => {
      mocks.putSettings.mockRejectedValue(new Error('HTTP 500'))
      renderAdmin()
      const toggle = await screen.findByRole('switch', { name: 'Nutzer dürfen Gebiete anfragen' })
      await waitFor(() => expect(toggle).toBeEnabled())
      await userEvent.click(toggle)
      await waitFor(() =>
        expect(mocks.addToast).toHaveBeenCalledWith(
          expect.objectContaining({ type: 'error', title: 'Die Einstellung konnte nicht gespeichert werden.' }),
        ),
      )
    })
  })

  describe('list', () => {
    it('lists open requests first with requester, rectangle, functions and note', async () => {
      mocks.list.mockResolvedValue(
        page([
          makeAdminRequest({
            note: 'For my tours',
            requester: { id: 'u', username: 'alex', display_name: 'Alex Example' },
          }),
        ]),
      )
      renderAdmin()
      expect(await screen.findByText('Ausschnitt')).toBeInTheDocument()
      expect(mocks.list).toHaveBeenCalledWith('pending', undefined)
      expect(screen.getByText(/Von Alex Example/)).toBeInTheDocument()
      expect(screen.getByText(/von 10,5, 45,5 bis 11, 46/)).toBeInTheDocument()
      expect(screen.getByText('Notiz: For my tours')).toBeInTheDocument()
      expect(screen.getByText('Offen', { selector: 'span' })).toBeInTheDocument()
    })

    it('names a catalogue request by its region', async () => {
      mocks.list.mockResolvedValue(
        page([
          makeAdminRequest({
            kind: 'catalog',
            region_id: 'luxembourg',
            iso: ['LU'],
            region_label: 'Luxemburg',
            bbox: null,
          }),
        ]),
      )
      renderAdmin()
      expect(await screen.findByText('Luxemburg', { selector: 'span.font-medium' })).toBeInTheDocument()
    })

    it('filters by status and shows how an approval ended', async () => {
      mocks.list.mockImplementation(async (status?: string) =>
        page(
          status === 'approved'
            ? [
                makeAdminRequest({
                  id: 'a',
                  status: 'approved',
                  decided_at: '2026-12-02T10:00:00Z',
                  area_label: 'Mein Gebiet',
                  area_id: 'mein-gebiet',
                }),
              ]
            : [],
        ),
      )
      renderAdmin()
      expect(await screen.findByText('Keine Anfragen in dieser Ansicht.')).toBeInTheDocument()
      await userEvent.selectOptions(screen.getByLabelText('Anzeigen'), 'approved')
      expect(await screen.findByText(/Angenommen, Gebiet „Mein Gebiet“/)).toBeInTheDocument()
      expect(mocks.list).toHaveBeenLastCalledWith('approved', undefined)
      expect(screen.queryByRole('button', { name: /annehmen/i })).not.toBeInTheDocument()
      await userEvent.selectOptions(screen.getByLabelText('Anzeigen'), 'all')
      await waitFor(() => expect(mocks.list).toHaveBeenLastCalledWith(undefined, undefined))
    })

    it('shows a declined request with the note of the decision', async () => {
      mocks.list.mockResolvedValue(
        page([
          makeAdminRequest({ status: 'declined', decided_at: '2026-12-02T10:00:00Z', decision_note: 'Too large' }),
        ]),
      )
      renderAdmin()
      expect(await screen.findByText('Abgelehnt', { selector: 'span' })).toBeInTheDocument()
      expect(screen.getByText('Hinweis: Too large')).toBeInTheDocument()
    })

    it('loads further pages on demand', async () => {
      mocks.list.mockImplementation(async (_status?: string, cursor?: string) =>
        cursor === 'next-1'
          ? page([makeAdminRequest({ id: 'req-2', note: 'Second page' })])
          : page([makeAdminRequest({ note: 'First page' })], 'next-1'),
      )
      renderAdmin()
      expect(await screen.findByText('Notiz: First page')).toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: 'Weitere laden' }))
      expect(await screen.findByText('Notiz: Second page')).toBeInTheDocument()
      expect(screen.getByText('Notiz: First page')).toBeInTheDocument()
      expect(mocks.list).toHaveBeenLastCalledWith('pending', 'next-1')
      expect(screen.queryByRole('button', { name: 'Weitere laden' })).not.toBeInTheDocument()
    })

    it('marks a requester whose account is being deleted', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest({ requester_deleted: true })]))
      renderAdmin()
      expect(await screen.findByText(/Von alex \(Konto gelöscht\)/)).toBeInTheDocument()
    })

    it('says when the requests cannot be loaded', async () => {
      mocks.list.mockRejectedValue(new Error('HTTP 500'))
      renderAdmin()
      expect(await screen.findByText('Die Anfragen konnten nicht geladen werden.')).toBeInTheDocument()
      expect(screen.queryByText(i18n.t('geodata.requests.admin.empty'))).not.toBeInTheDocument()

      mocks.list.mockResolvedValue(page([makeAdminRequest({ note: 'First page' })]))
      await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
      expect(await screen.findByText('Notiz: First page')).toBeInTheDocument()
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })

    it('lets the list reload after a decision before it loads more', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest({ note: 'Declined soon' })], 'next-1'))
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: /ablehnen/i }))
      let finishReload = (_: GeoAdminAreaRequests) => {}
      mocks.list.mockImplementation((_status?: string, cursor?: string) =>
        cursor
          ? Promise.resolve(page([makeAdminRequest({ id: 'req-3', note: 'Next page' })]))
          : new Promise(resolve => {
              finishReload = resolve
            }),
      )
      await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Ablehnen' }))
      await waitFor(() => expect(mocks.list).toHaveBeenCalledTimes(2))
      const more = await screen.findByRole('button', { name: /^(Weitere laden|Laden\.\.\.)$/ })
      await userEvent.click(more)
      expect(mocks.list).toHaveBeenCalledTimes(2)
      expect(more).toBeDisabled()
      expect(screen.getByRole('status')).toHaveTextContent('Laden...')

      finishReload(page([makeAdminRequest({ id: 'req-2', note: 'Still open' })], 'next-2'))
      expect(await screen.findByText('Notiz: Still open')).toBeInTheDocument()
      expect(screen.queryByText('Notiz: Declined soon')).not.toBeInTheDocument()
      expect(screen.getByRole('status')).toBeEmptyDOMElement()
      await userEvent.click(screen.getByRole('button', { name: 'Weitere laden' }))
      expect(await screen.findByText('Notiz: Next page')).toBeInTheDocument()
      expect(mocks.list).toHaveBeenLastCalledWith('pending', 'next-2')
    })

    it('reports a missing connection', async () => {
      onlineManager.setOnline(false)
      try {
        mocks.list.mockRejectedValue(new Error('offline'))
        renderAdmin()
        expect(await screen.findByRole('alert')).toBeInTheDocument()
      } finally {
        cleanup()
        onlineManager.setOnline(true)
      }
    })

    it('keeps the requests when a further page or a refresh fails', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest({ note: 'First page' })], 'next-1'))
      renderAdmin()
      const more = await screen.findByRole('button', { name: 'Weitere laden' })
      mocks.list.mockRejectedValue(new Error('HTTP 500'))
      await userEvent.click(more)
      expect(await screen.findByRole('alert')).toHaveTextContent('Die Anfragen konnten nicht geladen werden.')
      expect(screen.getByText('Notiz: First page')).toBeInTheDocument()

      mocks.list.mockResolvedValue(page([makeAdminRequest({ id: 'req-2', note: 'Second page' })]))
      await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
      expect(await screen.findByText('Notiz: Second page')).toBeInTheDocument()
      expect(mocks.list).toHaveBeenLastCalledWith('pending', 'next-1')
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()

      // Declining reads the list again.
      mocks.list.mockRejectedValue(new Error('HTTP 500'))
      await userEvent.click(screen.getAllByRole('button', { name: /ablehnen/i })[0])
      await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Ablehnen' }))
      expect(await screen.findByRole('alert')).toBeInTheDocument()
      expect(screen.getByText('Notiz: First page')).toBeInTheDocument()
      expect(screen.getByText('Notiz: Second page')).toBeInTheDocument()
    })
  })

  describe('approve', () => {
    it('hands the request to the area dialog', async () => {
      const request = makeAdminRequest()
      mocks.list.mockResolvedValue(page([request]))
      const { onApprove } = renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' }))
      expect(onApprove).toHaveBeenCalledWith(request)
    })

    it('offers to edit the area a requested region is already instead of creating it', async () => {
      const request = makeAdminRequest({
        kind: 'catalog',
        region_id: 'luxembourg',
        iso: ['LU'],
        region_label: 'Luxemburg',
        bbox: null,
        features: ['coverage'],
      })
      mocks.list.mockResolvedValue(page([request]))
      const { onApprove } = renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Gebiet für die Anfrage von alex bearbeiten' }))
      expect(screen.queryByRole('button', { name: 'Anfrage von alex annehmen' })).not.toBeInTheDocument()
      expect(onApprove).toHaveBeenCalledWith(request)
    })

    it("offers to create the area again while the region's area is being removed", async () => {
      mocks.list.mockResolvedValue(
        page([makeAdminRequest({ kind: 'catalog', region_id: 'luxembourg', iso: ['LU'], bbox: null })]),
      )
      renderAdmin({ areas: [{ ...AREAS[0], requested_ops: ['delete'] }] })
      expect(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' })).toBeEnabled()
    })

    it('cannot start while areas cannot be created', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin({ canApprove: false })
      expect(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' })).toBeDisabled()
    })
  })

  describe('decline', () => {
    async function openDecline(request: GeoAdminAreaRequest = makeAdminRequest()) {
      mocks.list.mockResolvedValue(page([request]))
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex ablehnen' }))
      return screen.getByRole('dialog')
    }

    it('names a rectangle in the dialog with an article', async () => {
      const dialog = await openDecline()
      expect(dialog).toHaveTextContent('für den Ausschnitt wird abgelehnt.')
    })

    it('names a catalogue region in the dialog by its name', async () => {
      const dialog = await openDecline(
        makeAdminRequest({ kind: 'catalog', region_id: 'luxembourg', iso: ['LU'], bbox: null }),
      )
      expect(dialog).toHaveTextContent('für Luxemburg wird abgelehnt.')
    })

    it('declines with a trimmed note and reloads the list', async () => {
      const dialog = await openDecline()
      await userEvent.type(within(dialog).getByRole('textbox'), '  Too large ')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Ablehnen' }))
      await waitFor(() => expect(mocks.decline).toHaveBeenCalledWith('req-1', 'Too large'))
      await waitFor(() => expect(mocks.list).toHaveBeenCalledTimes(2))
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Anfrage abgelehnt' }))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    it('declines without a note', async () => {
      const dialog = await openDecline()
      await userEvent.click(within(dialog).getByRole('button', { name: 'Ablehnen' }))
      await waitFor(() => expect(mocks.decline).toHaveBeenCalledWith('req-1', undefined))
    })

    it('says so, reloads the list and closes when the request was decided meanwhile', async () => {
      mocks.decline.mockRejectedValue(new ApiError(409, '{}', { error: 'request_not_pending' }))
      const dialog = await openDecline()
      await userEvent.click(within(dialog).getByRole('button', { name: 'Ablehnen' }))
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
      expect(mocks.list).toHaveBeenCalledTimes(2)
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title: 'Die Anfrage wurde inzwischen entschieden oder zurückgezogen. Die Liste ist aktualisiert.',
        }),
      )
    })

    it('shows the limit of the note', async () => {
      mocks.decline.mockRejectedValue(new ApiError(422, '{}', { error: 'note_too_long', details: { max: 1000 } }))
      const dialog = await openDecline()
      await userEvent.click(within(dialog).getByRole('button', { name: 'Ablehnen' }))
      expect(await within(dialog).findByRole('alert')).toHaveTextContent('höchstens 1000 Zeichen')
    })
  })

  describe('link to an existing area', () => {
    it('preselects the area of the requested region and accepts the request with it', async () => {
      mocks.list.mockResolvedValue(
        page([
          makeAdminRequest({
            kind: 'catalog',
            region_id: 'luxembourg',
            iso: ['LU'],
            region_label: 'Luxemburg',
            bbox: null,
          }),
        ]),
      )
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const dialog = screen.getByRole('dialog')
      expect(within(dialog).getByLabelText('Gebiet')).toHaveValue('luxembourg')
      await userEvent.type(within(dialog).getByRole('textbox'), 'Already covered')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' }))
      await waitFor(() => expect(mocks.approve).toHaveBeenCalledWith('req-1', 'luxembourg', 'Already covered'))
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Anfrage angenommen' }))
    })

    it('needs an area to be chosen', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const dialog = screen.getByRole('dialog')
      expect(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' })).toBeDisabled()
      await userEvent.selectOptions(within(dialog).getByLabelText('Gebiet'), 'luxembourg')
      expect(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' })).toBeEnabled()
    })

    it('keeps the dialog open and names the problem when the area is gone', async () => {
      mocks.approve.mockRejectedValue(new ApiError(422, '{}', { error: 'area_not_found' }))
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const dialog = screen.getByRole('dialog')
      await userEvent.selectOptions(within(dialog).getByLabelText('Gebiet'), 'luxembourg')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' }))
      expect(await within(dialog).findByRole('alert')).toHaveTextContent('Dieses Gebiet gibt es nicht mehr')
      expect(screen.getByRole('dialog')).toBeInTheDocument()
    })

    it('says so, reloads and closes when the request was decided meanwhile', async () => {
      mocks.approve.mockRejectedValue(new ApiError(409, '{}', { error: 'request_not_pending' }))
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin()
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const dialog = screen.getByRole('dialog')
      await userEvent.selectOptions(within(dialog).getByLabelText('Gebiet'), 'luxembourg')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' }))
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
      expect(mocks.list).toHaveBeenCalledTimes(2)
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'warning' }))
    })

    it('does not offer an area that is being removed', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin({
        areas: [
          { ...AREAS[0], requested_ops: ['delete'] },
          makeArea({ id: 'other', label: 'Anderes Gebiet', region_id: 'other', kind: 'catalog' }),
        ],
      })
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const select = within(screen.getByRole('dialog')).getByLabelText('Gebiet')
      expect(within(select).queryByRole('option', { name: 'Luxemburg' })).not.toBeInTheDocument()
      expect(within(select).getByRole('option', { name: 'Anderes Gebiet' })).toBeInTheDocument()
    })

    it('says that there is no area to link to', async () => {
      mocks.list.mockResolvedValue(page([makeAdminRequest()]))
      renderAdmin({ areas: [] })
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex mit einem Gebiet verknüpfen' }))
      const dialog = screen.getByRole('dialog')
      expect(within(dialog).getByText(/Es gibt noch kein Gebiet/)).toBeInTheDocument()
      expect(within(dialog).getByRole('button', { name: 'Verknüpfen und annehmen' })).toBeDisabled()
    })
  })
})
