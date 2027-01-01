import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { expect, it, vi } from 'vitest'
import { fetchDevices } from '@/api/hardware'
import { i18n } from '@/i18n/i18n'
import GearFilterInput from '../GearFilterInput'

vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(async () => []) }))

// jsdom has no scrollIntoView, which the open list calls.
Element.prototype.scrollIntoView = vi.fn()

it('tells a sensor from the app of the same name', async () => {
  await i18n.changeLanguage('en')
  vi.mocked(fetchDevices).mockResolvedValue([
    { id: 'pod', type: 'sensor', product_name: 'Synthetic pod', device_types: ['stride_speed_distance'] },
    { id: 'app', type: 'sensor', product_name: 'Synthetic pod', device_types: ['app_running_power'] },
  ] as Awaited<ReturnType<typeof fetchDevices>>)
  const onDeviceChange = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <GearFilterInput value={[]} onChange={vi.fn()} onDeviceChange={onDeviceChange} />
    </QueryClientProvider>,
  )

  fireEvent.click(screen.getByRole('textbox'))
  expect(await screen.findByRole('button', { name: /^Synthetic pod ?Sensor$/ })).toBeInTheDocument()
  fireEvent.change(screen.getByRole('textbox'), { target: { value: '(app' } })
  expect(screen.queryByRole('button', { name: /^Synthetic pod ?Sensor$/ })).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: /^Synthetic pod \(app\) ?App$/ }))
  expect(onDeviceChange).toHaveBeenCalledWith([
    { id: 'app', name: 'Synthetic pod (app)', deviceType: 'sensor', state: 'include' },
  ])
})
