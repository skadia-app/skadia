import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: mocks.apiClient }))

import NotificationCenter from './NotificationCenter'

function Address() {
  const { pathname, search } = useLocation()
  return <output>{pathname + search}</output>
}

describe('NotificationCenter links', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('opens the segments that a private zone hid', async () => {
    const item = { read: false, created_at: '2026-12-01T00:00:00Z' }
    mocks.apiClient.mockResolvedValue({
      unread_count: 2,
      items: [
        {
          ...item,
          id: 'n1',
          category: 'privacy',
          title: 'Segments are private now',
          data: { message_key: 'notifications.privacy.segmentsHidden', message_params: { count: 2 } },
        },
        { ...item, id: 'n2', category: 'custom', title: 'Something else' },
      ],
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={['/dashboard']}>
          <NotificationCenter />
          <Address />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByRole('button'))
    expect(await screen.findByText('Something else')).toBeInTheDocument()
    expect(screen.getAllByRole('link')).toHaveLength(1)

    fireEvent.click(screen.getByRole('link', { name: '2 Segmente sind jetzt privat' }))
    expect(screen.getByRole('status')).toHaveTextContent('/segments?zone_hidden=true')
    expect(screen.queryByText('Something else')).not.toBeInTheDocument()
  })
})
