import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { updateCustomMapMarker } from '@/api/customMaps'
import { i18n } from '@/i18n/i18n'
import CustomMapsPanel from './CustomMapsPanel'

vi.mock('@/api/customMaps', () => {
  const marker = (id: string, name: string, color: string | null) => ({
    id,
    map_id: 'map-1',
    name,
    lat: 46.5,
    lng: 9.5,
    color,
    description: 'Water tap',
  })
  return {
    listCustomMaps: vi.fn(async () => [
      { id: 'map-1', name: 'Sample map', color: '#2244FF', is_visible: true, marker_count: 3 },
    ]),
    listCustomMapMarkers: vi.fn(async () => [
      marker('plain', 'Plain marker', null),
      marker('own', 'Own marker', '#00AA00'),
      marker('invalid', 'Invalid marker', 'red'),
    ]),
    updateCustomMapMarker: vi.fn(async () => ({})),
  }
})

vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

async function openEditor(marker: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  render(
    <QueryClientProvider client={client}>
      <CustomMapsPanel onAddMarkerMode={vi.fn()} addMarkerModeMapID={null} onClose={vi.fn()} />
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByText('Sample map'))
  fireEvent.click(await screen.findByRole('button', { name: marker }))
  return { invalidate }
}

async function savedFields() {
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(updateCustomMapMarker).toHaveBeenCalledTimes(1))
  // The request body is JSON, so a key holding undefined is not sent.
  return JSON.parse(JSON.stringify(vi.mocked(updateCustomMapMarker).mock.calls[0][2]))
}

const savedColor = async () => (await savedFields()).color

const useMapColor = () => screen.getByRole('checkbox', { name: 'Use map color' })

function pickColor(current: string, next: string) {
  fireEvent.click(screen.getByTitle(current))
  fireEvent.change(screen.getByPlaceholderText('#RRGGBB'), { target: { value: next } })
}

describe('CustomMapsPanel marker editor', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    vi.mocked(updateCustomMapMarker).mockClear()
  })

  it.each(['Plain marker', 'Own marker'])('does not send the color when %s is only renamed', async marker => {
    await openEditor(marker)
    fireEvent.change(screen.getByPlaceholderText('Name'), { target: { value: 'Renamed' } })

    expect(await savedColor()).toBeUndefined()
  })

  it('shows that a marker without a color uses the map color', async () => {
    await openEditor('Plain marker')

    expect(useMapColor()).toBeChecked()
    expect(screen.getByTitle('#2244FF')).toBeInTheDocument()
  })

  it('clears the own color', async () => {
    const { invalidate } = await openEditor('Own marker')
    expect(useMapColor()).not.toBeChecked()
    fireEvent.click(useMapColor())
    expect(screen.getByTitle('#2244FF')).toBeInTheDocument()

    expect(await savedColor()).toBeNull()
    // The map layer reloads the markers and draws this one in the map color.
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['all-custom-map-markers'] }))
  })

  it('keeps the own color when the map color is chosen and undone', async () => {
    await openEditor('Own marker')
    fireEvent.click(useMapColor())
    fireEvent.click(useMapColor())

    expect(screen.getByTitle('#00AA00')).toBeInTheDocument()
    expect(await savedColor()).toBeUndefined()
  })

  it('removes a stored value that is not a hex color', async () => {
    await openEditor('Invalid marker')
    expect(useMapColor()).toBeChecked()

    expect(await savedColor()).toBeNull()
  })

  it('sends a picked color', async () => {
    await openEditor('Plain marker')
    pickColor('#2244FF', '#AA0000')
    expect(useMapColor()).not.toBeChecked()

    expect(await savedColor()).toBe('#AA0000')
  })

  it('removes the description', async () => {
    await openEditor('Plain marker')
    fireEvent.change(screen.getByDisplayValue('Water tap'), { target: { value: ' ' } })

    expect((await savedFields()).description).toBe('')
  })

  it('leaves out an unchanged description', async () => {
    await openEditor('Plain marker')
    fireEvent.change(screen.getByDisplayValue('Plain marker'), { target: { value: 'Renamed marker' } })

    const fields = await savedFields()
    expect(fields.name).toBe('Renamed marker')
    expect(fields.description).toBeUndefined()
  })
})
