import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GearComponent } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import ComponentsList from './ComponentsList'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

function show(components: GearComponent[], currency?: string) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ComponentsList gearId="bike" gearType="bike" currency={currency} components={components} />
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

describe('ComponentsList', () => {
  it('asks for the price in the currency of the equipment and names none while it is unknown', async () => {
    show([], 'CHF')
    await userEvent.click(screen.getByRole('button', { name: /Hinzufügen/ }))
    expect(screen.getByPlaceholderText('Kaufpreis (CHF)')).toBeTruthy()
    cleanup()
    show([])
    await userEvent.click(screen.getByRole('button', { name: /Hinzufügen/ }))
    expect(screen.getByPlaceholderText('Kaufpreis')).toBeTruthy()
  })
})
