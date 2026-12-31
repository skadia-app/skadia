import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import ActivityEditorPage from '@/pages/ActivityEditorPage'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn() }))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))
vi.mock('@/api/activities', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activities')>()),
  fetchActivity: vi.fn().mockResolvedValue({ id: 'activity-1', title: 'Synthetic ride', sport_type: 'cycling' }),
  fetchActivityStreams: vi.fn().mockResolvedValue([]),
}))
vi.mock('@/hooks/useActivityValueCheck', () => ({
  useActivityValueCheck: () => undefined,
  useValueCheckSettle: () => undefined,
}))
vi.mock('@/components/editor/EditorMap', () => ({ EditorMap: () => null }))
vi.mock('@/components/activity/ActivityQuickEditModal', () => ({ default: () => null }))

function openAndApply(response: object) {
  mocks.apiClient.mockImplementation((path: string) =>
    Promise.resolve(
      path.endsWith('/edits/apply')
        ? response
        : { version: 1, edits: [{ type: 'trim_start', timestamp: '2021-06-13T07:05:00.000Z' }] },
    ),
  )
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/activities/activity-1/edit']}>
        <Routes>
          <Route path="/activities/:id/edit" element={<ActivityEditorPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('ActivityEditorPage apply', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mocks.apiClient.mockReset()
  })

  it('names the parts that were not recomputed', async () => {
    openAndApply({ id: 'activity-1', skipped_scopes: ['summits', 'surfaces'] })
    const apply = await screen.findByRole('button', { name: i18n.t('activityEditor.apply') })
    await vi.waitFor(() => expect(apply).toBeEnabled())
    fireEvent.click(apply)
    expect(
      await screen.findByText(
        'Edits applied and metrics recomputed. Not recomputed because not available on this server: Summits & passes and Surface types.',
      ),
    ).toBeInTheDocument()
  })

  it('only reports success when everything was recomputed', async () => {
    openAndApply({ id: 'activity-1' })
    const apply = await screen.findByRole('button', { name: i18n.t('activityEditor.apply') })
    await vi.waitFor(() => expect(apply).toBeEnabled())
    fireEvent.click(apply)
    expect(await screen.findByText('Edits applied and metrics recomputed.')).toBeInTheDocument()
  })
})
