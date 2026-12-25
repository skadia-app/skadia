import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { ModalContainer } from '@/components/Modal'
import { i18n } from '@/i18n/i18n'
import en from '@/i18n/locales/en.json'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import TargetObjectsPage from './TargetObjectsPage'

const api = vi.hoisted(() => ({
  createTargetPlace: vi.fn(),
  createTargetRegion: vi.fn(),
  listTargetPlaces: vi.fn(async () => ({ places: [] })),
  listTargetRegions: vi.fn(async () => ({ regions: [] })),
}))

vi.mock('@/api/targetObjects', () => ({ ...api, deleteTargetPlace: vi.fn(), deleteTargetRegion: vi.fn() }))
vi.mock('@/api/auth', () => ({ getMe: async () => ({ user_id: 'me' }) }))

beforeEach(() => i18n.changeLanguage('en'))
afterEach(() => vi.clearAllMocks())

const zoneRefusal = () => {
  const json = { title: 'Privacy Confirmation Required', code: 'segment_publish_privacy_confirmation_required' }
  return new ApiError(409, JSON.stringify(json), json)
}

function renderPage(path = '/objects') {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ToastProvider>
        <ModalProvider>
          <MemoryRouter initialEntries={[path]}>
            <TargetObjectsPage />
          </MemoryRouter>
          <ModalContainer />
        </ModalProvider>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

describe('TargetObjectsPage', () => {
  it.each([
    [
      'place',
      en.targetObjects.place,
      api.createTargetPlace,
      en.targetObjects.editor.savePlace,
      en.targetObjects.placeInZone,
    ],
    [
      'area',
      en.targetObjects.region,
      api.createTargetRegion,
      en.targetObjects.editor.saveRegion,
      en.targetObjects.regionInZone,
    ],
  ])('asks before it shows a %s in a private zone', async (_, tab, create, save, question) => {
    create.mockRejectedValueOnce(zoneRefusal()).mockResolvedValueOnce({})
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: tab }))
    fireEvent.change(screen.getByLabelText(en.targetObjects.editor.name), { target: { value: 'Example' } })
    fireEvent.click(screen.getByRole('button', { name: save }))

    expect(await screen.findByText(question)).toBeInTheDocument()
    expect(create).toHaveBeenCalledOnce()
    fireEvent.click(screen.getByRole('button', { name: en.segmentDetail.modals.showAnyway }))
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2))
    expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ name: 'Example', privacy_zone_confirmed: true }))
  })

  it('lists only the private objects of the user on request', async () => {
    const own = { search: '', limit: 100, owner: 'me', visibility_mode: 'private' }
    renderPage('/objects?own_private=true')
    await waitFor(() => expect(api.listTargetPlaces).toHaveBeenLastCalledWith(own))
    expect(api.listTargetRegions).toHaveBeenLastCalledWith(own)

    fireEvent.click(screen.getByRole('checkbox', { name: en.targetObjects.ownPrivate }))
    await waitFor(() => expect(api.listTargetPlaces).toHaveBeenLastCalledWith({ search: '', limit: 100 }))
  })
})
