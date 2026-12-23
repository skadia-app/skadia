import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import ComponentHistoryPanel from './ComponentHistoryPanel'

vi.mock('@/api/gear', () => ({
  getComponentHistory: vi.fn(async () => [
    { id: 'a', gear_id: 'bike', installed_at: '2025-03-01T10:00:00Z', removed_at: '2025-04-01T10:00:00Z' },
    { id: 'b', gear_id: '9be04d12-0000', installed_at: '2025-04-01T10:00:00Z' },
  ]),
  fetchGear: vi.fn(async () => [{ id: 'bike', name: 'Commuter' }]),
}))

it('names the equipment of each period and shows no id for one that is gone', async () => {
  await i18n.changeLanguage('en')
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ComponentHistoryPanel componentId="chain" />
    </QueryClientProvider>,
  )
  expect(await screen.findByText('Commuter')).toBeTruthy()
  expect(screen.getByText('Unknown equipment')).toBeTruthy()
  expect(screen.queryByText(/9be0/)).toBeNull()
})
