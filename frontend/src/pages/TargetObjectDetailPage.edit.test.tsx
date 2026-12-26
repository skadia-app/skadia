import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { ModalContainer } from '@/components/Modal'
import { i18n } from '@/i18n/i18n'
import en from '@/i18n/locales/en.json'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import TargetObjectDetailPage from './TargetObjectDetailPage'

const api = vi.hoisted(() => ({
  getTargetPlace: vi.fn(),
  updateTargetPlace: vi.fn(),
}))

vi.mock('@/api/targetObjects', () => ({
  ...api,
  deleteTargetPlace: vi.fn(),
  deleteTargetRegion: vi.fn(),
  getTargetRegion: vi.fn(),
  updateTargetRegion: vi.fn(),
}))
vi.mock('@/api/auth', () => ({ getMe: async () => ({ user_id: 'me' }) }))
vi.mock('@/components/target-overlays/TargetOverlayTabs', () => ({ default: () => null }))

beforeEach(() => i18n.changeLanguage('en'))
afterEach(() => vi.clearAllMocks())

const place = {
  id: 'p1',
  owner_user_id: 'me',
  name: 'Example',
  place_kind: 'custom',
  visibility: 'private',
  geometry: { type: 'Point', coordinates: [8, 47] },
}

async function openEditor(object: object) {
  api.getTargetPlace.mockResolvedValue({ place: object })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ToastProvider>
        <ModalProvider>
          <MemoryRouter initialEntries={['/objects/place/p1']}>
            <Routes>
              <Route path="/objects/:kind/:id" element={<TargetObjectDetailPage />} />
            </Routes>
          </MemoryRouter>
          <ModalContainer />
        </ModalProvider>
      </ToastProvider>
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByRole('button', { name: en.targetObjects.detail.edit }))
}

const save = () => fireEvent.click(screen.getByRole('button', { name: en.targetObjects.detail.updatePlace }))

describe('changing a place on its page', () => {
  it('asks before it shows the place in a private zone', async () => {
    const json = { title: 'Privacy Confirmation Required', code: 'segment_publish_privacy_confirmation_required' }
    api.updateTargetPlace.mockRejectedValueOnce(new ApiError(409, JSON.stringify(json), json)).mockResolvedValueOnce({})
    await openEditor(place)
    fireEvent.change(screen.getByLabelText(en.targetObjects.access.visibility), { target: { value: 'public' } })
    save()

    expect(await screen.findByText(en.targetObjects.placeInZone)).toBeInTheDocument()
    expect(api.updateTargetPlace).toHaveBeenCalledExactlyOnceWith('p1', { visibility: 'public' })
    fireEvent.click(screen.getByRole('button', { name: en.segmentDetail.modals.showAnyway }))
    await waitFor(() => expect(api.updateTargetPlace).toHaveBeenCalledTimes(2))
    expect(api.updateTargetPlace).toHaveBeenLastCalledWith('p1', { visibility: 'public', privacy_zone_confirmed: true })
  })

  it('sends only the name of someone who may only change that', async () => {
    api.updateTargetPlace.mockResolvedValueOnce({})
    await openEditor({ ...place, owner_user_id: 'other', effective_permissions: ['edit_metadata'] })
    fireEvent.change(screen.getByLabelText(en.targetObjects.editor.name), { target: { value: 'Renamed' } })
    save()
    await waitFor(() => expect(api.updateTargetPlace).toHaveBeenCalledExactlyOnceWith('p1', { name: 'Renamed' }))
  })
})
