import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopQuery } from '@/api/workshop'
import { useCostName } from '../costs/costNames'
import { i18n } from '@/i18n/i18n'
import { detailProps, records } from '@/test/workshopDetailFixtures'
import { EquipmentCosts } from './EquipmentCosts'

const { costs, comparisons, workshop } = vi.hoisted(() => ({
  costs: vi.fn(),
  comparisons: vi.fn(),
  workshop: vi.fn(),
}))
vi.mock('../costs/WorkshopCosts', () => ({ WorkshopCosts: (props: unknown) => costs(props) }))
vi.mock('../costs/WorkshopComparisons', () => ({ WorkshopComparisons: (props: unknown) => comparisons(props) }))
vi.mock('@/api/workshop', () => ({ useWorkshop: workshop }))
vi.mock('@tanstack/react-query', async original => ({
  ...(await original<typeof import('@tanstack/react-query')>()),
  useQuery: () => ({ data: [{ id: 'gravel-bike', name: 'Gravel bike' }] }),
}))
vi.mock('../useRecords', () => ({ useRecords: () => records({ events: [] }) }))
vi.mock('../../useDocuments', async importOriginal => ({
  ...(await importOriginal<typeof import('../../useDocuments')>()),
  useGearDocuments: () => ({ data: [] }),
}))

function CountsTowards() {
  const costName = useCostName()
  return <p>{`${costName('gear', 'gravel-bike')}, ${costName('gear', '0123456789')}`}</p>
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
  costs.mockReturnValue(null)
  comparisons.mockReturnValue(null)
  workshop.mockImplementation((query: WorkshopQuery) => ({
    data: { costs: { totals: [], label: `${query.view}:${query.from ?? 'all'}` } },
  }))
})

describe('EquipmentCosts', () => {
  it('shows postings of the selected range next to the complete ledger', () => {
    const props = detailProps()
    props.selection = { ...props.selection, range: { from: '2025-01-01', through: '2025-12-31' } }
    render(<EquipmentCosts {...props} />)
    const ledger = costs.mock.lastCall?.[0]
    expect(ledger.costs.label).toBe('costs:2025-01-01')
    expect(ledger.allCosts.label).toBe('costs:all')
    expect(ledger.query).toEqual({ gear: 'bike', from: '2025-01-01', through: '2025-12-31' })
    expect(ledger.rows.map((row: { name: string }) => row.name)).toEqual(['Trail bike', 'Chain #3'])
    ledger.onReview([{ kind: 'cost' }], vi.fn())
    expect(props.editors.start).toHaveBeenCalled()
  })

  it('names parts the cost views list beyond the current rows, once each', () => {
    const props = detailProps()
    const stored = { ...props.rows[0], target: { kind: 'part' as const, id: 'stored' }, name: 'Stored chain' }
    workshop.mockImplementation(() => ({ data: { costs: { totals: [] }, items: [props.rows[0], stored] } }))
    render(<EquipmentCosts {...props} />)
    const names = costs.mock.lastCall?.[0].rows.map((row: { name: string }) => row.name)
    expect(names).toEqual(['Trail bike', 'Chain #3', 'Stored chain'])
    expect(comparisons.mock.lastCall?.[0].rows.map((row: { name: string }) => row.name)).toEqual(names)
  })

  it('names other equipment a posting counts towards', () => {
    costs.mockImplementation(() => <CountsTowards />)
    render(<EquipmentCosts {...detailProps()} />)
    expect(screen.getByText('Gravel bike, Unknown equipment')).toBeTruthy()
  })

  it('leaves fetching a comparison to the comparison and fills its fields from the address', () => {
    const props = detailProps()
    props.selection = { ...props.selection, range: { from: '2025-01-01', through: '2025-12-31' } }
    props.links.search = new URLSearchParams('secondFrom=2024-01-01&secondThrough=2024-12-31')
    render(<EquipmentCosts {...props} />)
    expect(workshop).not.toHaveBeenCalledWith(expect.objectContaining({ view: 'compare' }), expect.anything())
    const panel = comparisons.mock.lastCall?.[0]
    expect(panel.costs).toBeUndefined()
    expect(panel.onQueryChange).toBeUndefined()
    expect(panel.query).toEqual(
      expect.objectContaining({
        gear: 'bike',
        from: '2025-01-01',
        secondFrom: '2024-01-01',
        secondThrough: '2024-12-31',
      }),
    )
    panel.onPositionClear()
    expect(props.links.edit).toHaveBeenCalledWith({ position: null }, true)
  })
})
