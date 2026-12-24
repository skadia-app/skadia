import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { createChainRotation, getChainRotation } from '@/api/gear'
import type { GearComponent } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import ChainRotationSection from './ChainRotationSection'

vi.mock('@/api/gear', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/gear')>()),
  getChainRotation: vi.fn(),
  createChainRotation: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage('en')
  vi.mocked(getChainRotation).mockResolvedValue(null as never)
})

it('needs a name for a new rotation and says when creating it fails', async () => {
  vi.mocked(createChainRotation).mockRejectedValue(new Error('refused'))
  const chains = ['Chain A', 'Chain B'].map(name => ({ id: name, name, type: 'bike.chain' }) as GearComponent)
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ChainRotationSection gearId="bike" components={chains} />
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByRole('button', { name: 'Create rotation' }))
  for (const box of screen.getAllByRole('checkbox')) fireEvent.click(box)
  const create = screen.getByRole('button', { name: /^Create/ })
  const [name] = screen.getAllByRole('textbox')
  fireEvent.change(name, { target: { value: '  ' } })
  expect(create).toBeDisabled()
  expect(screen.getByRole('alert')).toBeTruthy()
  fireEvent.change(name, { target: { value: ' Winter ' } })
  expect(screen.queryByRole('alert')).toBeNull()
  fireEvent.click(create)
  await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy())
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  fireEvent.click(screen.getByRole('button', { name: 'Create rotation' }))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(vi.mocked(createChainRotation).mock.calls[0][1]).toMatchObject({ name: 'Winter' })
})
