import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { getActiveSchema } from '@/lib/gearSchema'
import { detailProps } from '@/test/workshopDetailFixtures'
import { EquipmentOverview } from './EquipmentOverview'

vi.mock('@/components/gear/detail/GearImages', () => ({ GearImagesSection: () => null }))
vi.mock('@/components/GearDocumentSection', () => ({ default: () => null }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
})

describe('EquipmentOverview', () => {
  it('does not repeat the notices and recent changes of the header and the tabs', () => {
    render(<EquipmentOverview {...detailProps()} />)
    expect(screen.queryByRole('region', { name: 'Upcoming work' })).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Recent changes' })).not.toBeInTheDocument()
  })

  it('links to the history for the recent changes', () => {
    const props = detailProps()
    render(<EquipmentOverview {...props} />)
    fireEvent.click(screen.getByRole('button', { name: 'Recent changes' }))
    expect(props.links.switchTab).toHaveBeenCalledWith('history')
  })

  it('keeps purchase and status, drops the duplicate usage cards and edits sports through the workshop', () => {
    const props = detailProps()
    render(<EquipmentOverview {...props} />)
    const facts = screen.getByRole('region', { name: 'Purchase and status' })
    expect(within(facts).getByText('Active')).toBeInTheDocument()
    expect(within(facts).getByText('Example')).toBeInTheDocument()
    expect(screen.queryByText('Activities')).not.toBeInTheDocument()
    const sports = screen.getByRole('region', { name: 'Sports' })
    // Shown only: nothing in it looks like it could be saved here.
    expect(within(sports).getAllByRole('button')).toHaveLength(1)
    fireEvent.click(within(sports).getByRole('button', { name: 'Edit' }))
    expect(props.editors.openEquipment).toHaveBeenCalledWith('sports')
  })

  it('shows the usage recorded at the start and opens its editor', () => {
    const props = detailProps()
    const row = { ...props.head.gear! }
    const { rerender } = render(<EquipmentOverview {...props} row={{ ...row, lifetime: {} }} />)
    const openings = screen.getByRole('region', { name: 'Opening balances' })
    expect(within(openings).getByText('No opening balances recorded yet.')).toBeInTheDocument()
    fireEvent.click(within(openings).getByRole('button', { name: 'Edit' }))
    expect(props.editors.openEquipment).toHaveBeenCalledWith('opening')
    const opening = {
      source: 'manual',
      estimated: false,
      target: row.target,
      at: '2026-03-01T12:00:00Z',
      value: 500000,
    }
    const lifetime = { distance_m: { opening } } as unknown as typeof row.lifetime
    rerender(<EquipmentOverview {...props} row={{ ...row, lifetime }} zone="UTC" />)
    expect(within(openings).getByText(/500\.0 km/)).toBeInTheDocument()
  })

  it('moves the focus to a section named in the address', () => {
    const props = detailProps()
    props.links.search = new URLSearchParams('section=sports')
    render(<EquipmentOverview {...props} />)
    expect(screen.getByRole('region', { name: 'Sports' })).toHaveFocus()
  })

  it('shows the model year and the links of the equipment', () => {
    const props = detailProps()
    const row = {
      ...props.head.gear!,
      identity: {
        name: 'Ridge',
        typeKey: 'bike',
        attributes: { model_year: 2020 },
        links: [{ url: 'https://shop.example/bikes/ridge.html', label: 'Dealer' }],
        definition: { target: props.head.gear!.target, typeKey: 'bike' },
      },
    }
    render(<EquipmentOverview {...props} row={row} />)
    const facts = screen.getByRole('region', { name: 'Purchase and status' })
    expect(within(facts).getByText('Model year').nextElementSibling).toHaveTextContent('2020')
    const link = within(facts).getByRole('link', { name: /Dealer/ })
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
  })

  it('shows the fields the template of the equipment adds', () => {
    const props = detailProps()
    const template = getActiveSchema().templates!.find(item => item.key === 'bike')!
    expect(template.attributeKeys).toContain('bike.speeds')
    const row = {
      ...props.head.gear!,
      identity: {
        name: 'Ridge',
        typeKey: 'bike',
        templateKey: template.key,
        attributes: { 'bike.speeds': 12 },
        definition: { target: props.head.gear!.target, typeKey: 'bike', template },
      },
    }
    render(<EquipmentOverview {...props} gear={{ ...props.gear, type: 'bike', weight_g: 9850 }} row={row} />)
    const facts = screen.getByRole('region', { name: 'Purchase and status' })
    expect(within(facts).getByText('Number of speeds').nextElementSibling).toHaveTextContent('12')
    expect(within(facts).getByText('Weight').nextElementSibling).toHaveTextContent('9,850 g')
  })

  it('shows what sets equipment of one sport apart', () => {
    const props = detailProps()
    const attributes = { 'ski.type': 'touring', length_cm: { value: 171.5, unit: 'cm' } }
    const gear = { ...props.gear, type: 'ski', attributes }
    render(<EquipmentOverview {...props} gear={gear} />)
    const facts = screen.getByRole('region', { name: 'Purchase and status' })
    expect(within(facts).getByText('Type').nextElementSibling).toHaveTextContent('Touring')
    expect(within(facts).getByText('Length').nextElementSibling).toHaveTextContent('171.5 cm')
  })
})
