import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getProfileDefaults, type ProfileDefaultsResponse } from '@/api/routes'
import type { ProfileConfig } from '@/lib/routingProfiles'
import ProfileEditor from '../ProfileEditor'

vi.mock('@/api/routes', () => ({ getProfileDefaults: vi.fn() }))

const UPHILL = 'Aufstiegskosten'

const WAY_COSTS = [
  'path_cost',
  'track_cost',
  'track_grade1_cost',
  'track_grade2_cost',
  'track_grade3_cost',
  'track_grade4_cost',
  'track_grade5_cost',
  'footway_cost',
  'cycleway_cost',
  'bridleway_cost',
  'pedestrian_cost',
  'residential_cost',
  'service_cost',
  'unclassified_cost',
  'tertiary_cost',
  'secondary_cost',
  'primary_cost',
]

const defaults = {
  profile: 'hiking',
  uphill_cost: 5,
  turn_cost: 20,
  ...Object.fromEntries(WAY_COSTS.map(key => [key, 2])),
} as ProfileDefaultsResponse

/** The editor with a parent that keeps the profile, as the planner does. */
function renderEditor(initial: ProfileConfig = { profile: 'hiking' }) {
  const onChange = vi.fn()
  function Parent() {
    const [config, set] = useState(initial)
    return (
      <ProfileEditor
        config={config}
        onChange={next => {
          onChange(next)
          set(next)
        }}
      />
    )
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Parent />
    </QueryClientProvider>,
  )
  return { onChange }
}

/** The slider and the number of a field in an opened section. */
async function field(section: RegExp, label: string) {
  const name = await screen.findByText(label).catch(() => {
    fireEvent.click(screen.getByRole('button', { name: section }))
    return screen.findByText(label)
  })
  const row = name.closest<HTMLElement>('.space-y-1')!
  return {
    slider: within(row).getByRole('slider') as HTMLInputElement,
  }
}

describe('ProfileEditor values', () => {
  beforeEach(() => {
    vi.mocked(getProfileDefaults).mockReset()
    vi.mocked(getProfileDefaults).mockResolvedValue(defaults)
  })

  it('selects a profile once and shows its defaults when they arrive', async () => {
    let arrive!: () => void
    vi.mocked(getProfileDefaults).mockImplementation(profile =>
      profile === 'mtb'
        ? new Promise(resolve => {
            arrive = () => resolve({ ...defaults, profile: 'mtb', uphill_cost: 9 })
          })
        : Promise.resolve(defaults),
    )
    const { onChange } = renderEditor()
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('5')

    fireEvent.click(screen.getByRole('button', { name: 'MTB' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'mtb' })
    expect(await screen.findByText('Lade Profil-Defaults...')).toBeInTheDocument()

    arrive()
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('9')
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('offers to load missing defaults again', async () => {
    vi.mocked(getProfileDefaults).mockRejectedValueOnce(new Error('offline'))
    renderEditor()
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut versuchen' }))
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('5')
  })

  it('keeps only values that differ from the profile', async () => {
    const { onChange } = renderEditor({ profile: 'hiking', uphill_cost: 30, turn_cost: 50 })
    const { slider } = await field(/Höhe/, UPHILL)
    fireEvent.change(slider, { target: { value: '5' } })
    fireEvent.pointerUp(slider)
    expect(onChange).toHaveBeenLastCalledWith({ profile: 'hiking', turn_cost: 50 })
  })

  it('resets the values of one section', async () => {
    const { onChange } = renderEditor({ profile: 'hiking', uphill_cost: 30, turn_cost: 50 })
    fireEvent.click(screen.getAllByTitle('Sektion zurücksetzen')[0])
    expect(onChange).toHaveBeenLastCalledWith({ profile: 'hiking', turn_cost: 50 })
  })
})
