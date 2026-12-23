import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopOperation, WorkshopPreview } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { ChangePreviewContent } from './ChangePreviewContent'

vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

function operation(order: number, op: Pick<WorkshopOperation, 'kind' | 'target' | 'data'>): WorkshopOperation {
  return {
    id: `op-${order}`,
    requestId: 'batch',
    sequence: order,
    at: '2026-04-01T07:30:00Z',
    order,
    version: 1,
    source: 'manual',
    ...op,
  }
}

function preview(operations: WorkshopOperation[]): WorkshopPreview {
  return { revision: '1', digest: 'digest', operations, impact: null, issues: null }
}

describe('ChangePreviewContent', () => {
  it('names a registered receipt by its title and shows a booking recorded at midnight with its date only', () => {
    const booking = {
      ...operation(1, {
        kind: 'cost',
        target: { kind: 'part', id: 'fork' },
        data: { cost: { posting: { kind: 'service', state: 'booked', receiptIds: ['bill'] } } } as never,
      }),
      at: '2026-02-21T23:00:00Z',
    }
    const receipt = operation(2, {
      kind: 'cost',
      target: { kind: 'account', id: '' },
      data: { cost: { receipt: { id: 'bill' } } } as never,
    })
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={target => (target.kind === 'part' ? 'Fork' : undefined)}
        preview={{ ...preview([booking, receipt]), receiptTitles: { bill: 'Fork service invoice' } }}
      />,
    )
    expect(screen.getByText('Booking · Fork')).toBeTruthy()
    expect(screen.getByText('Feb 22, 2026')).toBeTruthy()
    expect(screen.getByText('Receipt · Fork service invoice')).toBeTruthy()
    expect(screen.getByText('Apr 1, 2026, 09:30 AM')).toBeTruthy()
  })

  it('shows no ids for a receipt and an activity nobody names', () => {
    const receipt = operation(1, {
      kind: 'cost',
      target: { kind: 'account', id: '' },
      data: {
        cost: { receipt: { id: '5a1f33c7-0000' } },
        anchor: { activityId: '9be04d12-0000', boundary: 'start' },
      } as never,
    })
    const { container } = render(<ChangePreviewContent zone="UTC" preview={preview([receipt])} />)
    expect(screen.getByText('Receipt · Receipt without a name')).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Open activity' })).toBeTruthy()
    expect(container.textContent).not.toMatch(/5a1f|9be0/)
  })

  it('names equipment and parts created in the same preview', () => {
    const identity = (name: string) => ({ name, typeKey: 'chain' }) as never
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={() => undefined}
        preview={preview([
          operation(1, {
            kind: 'create',
            target: { kind: 'gear', id: 'new-bike' },
            data: { identity: identity('Field bike') },
          }),
          operation(2, {
            kind: 'create',
            target: { kind: 'part', id: 'new-chain' },
            data: { identity: identity('Spare chain') },
          }),
          operation(3, {
            kind: 'move',
            target: { kind: 'part', id: 'new-chain' },
            data: { moves: [{ partId: 'new-chain', gearId: 'new-bike' }] },
          }),
          operation(4, {
            kind: 'service',
            target: { kind: 'part', id: 'new-chain' },
            data: { service: { event: {} } },
          }),
        ])}
      />,
    )
    expect(screen.getByText('Spare chain (new) → Field bike')).toBeTruthy()
    // The mounting names the new part, so its creation is no entry of its own.
    expect(screen.getAllByText(/^Added/)).toHaveLength(1)
    expect(screen.getByText('Maintenance · Spare chain')).toBeTruthy()
    expect(screen.queryByText(/Part → Equipment/)).toBeNull()
  })

  it('names an edited part and does not call it new when it is mounted as well', () => {
    const target = { kind: 'part', id: 'chain' }
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={item => (item.kind === 'part' ? 'Chain' : 'Bike')}
        preview={preview([
          operation(1, { kind: 'edit', target, data: { identity: { name: 'Chain' } as never } }),
          operation(2, { kind: 'move', target, data: { moves: [{ partId: 'chain', gearId: 'bike' }] } }),
        ])}
      />,
    )
    expect(screen.getByText(/ · Chain$/)).toBeTruthy()
    expect(screen.getByText('Chain → Bike')).toBeTruthy()
  })

  it('keeps the generic label for targets nobody names', () => {
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        preview={preview([
          operation(1, { kind: 'status', target: { kind: 'part', id: 'unknown' }, data: { state: 'stored' } }),
        ])}
      />,
    )
    expect(screen.getByText('Status change · Part')).toBeTruthy()
  })

  it('labels readings and measurement series as measurements, not maintenance', () => {
    const target = { kind: 'part', id: 'chain' }
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={() => 'Chain #3'}
        preview={preview([
          operation(1, { kind: 'service', target, data: { service: { series: { id: 'wear', name: 'Stretch' } } } }),
          operation(2, { kind: 'service', target, data: { service: { point: { seriesId: 'wear', value: 0.4 } } } }),
          operation(3, { kind: 'service', target, data: { service: { event: {} } } }),
        ])}
      />,
    )
    expect(screen.getByText('Measurement series · Chain #3')).toBeTruthy()
    expect(screen.getByText('Reading · Chain #3')).toBeTruthy()
    expect(screen.getByText('Maintenance · Chain #3')).toBeTruthy()
  })

  it('shows the volume of a refill', () => {
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={target => (target.id === 'fill' ? 'Sealant' : 'Wheel')}
        preview={preview([
          operation(1, {
            kind: 'work',
            target: { kind: 'part', id: 'fill' },
            data: { actions: [{ kind: 'refill', partId: 'fill', parentId: 'wheel', volume: 30, unit: 'ml' }] },
          }),
        ])}
      />,
    )
    expect(screen.getByText('Refill · Sealant · 30 ml')).toBeTruthy()
  })

  it('names affected activities by their titles and the others neutrally', async () => {
    const impact = {
      target: { kind: 'part', id: 'chain' },
      activities: ['a1b2c3d4-0001', 'e5f6a7b8-0002', 'c9d0e1f2-0003'],
      before: {},
      after: {},
    }
    render(
      <ChangePreviewContent
        zone="UTC"
        targetLabel={() => 'Chain'}
        preview={{
          ...preview([]),
          impact: [impact],
          activityTitles: { 'a1b2c3d4-0001': 'Evening loop', 'e5f6a7b8-0002': 'Ride of Apr 2' },
        }}
      />,
    )
    const details = screen.getByText('3 affected activities').closest('details') as HTMLDetailsElement
    details.open = true
    fireEvent(details, new Event('toggle'))
    expect((await screen.findAllByRole('link')).map(link => link.textContent)).toEqual([
      'Evening loop',
      'Ride of Apr 2',
      'Open activity',
    ])
  })

  it('says what a deletion takes back', () => {
    const recorded = operation(1, {
      kind: 'service',
      target: { kind: 'part', id: 'chain' },
      data: { service: { task: { name: 'Wax the chain' } } } as never,
    })
    const cancel = {
      ...operation(2, { kind: 'cancel', target: recorded.target, data: undefined as never }),
      supersedes: recorded.id,
    }
    render(
      <ChangePreviewContent
        zone="UTC"
        targetLabel={() => 'Chain'}
        preview={{ ...preview([cancel]), superseded: { [recorded.id]: recorded } }}
      />,
    )
    expect(screen.getByText(/^Delete: Maintenance plan · Chain$/)).toBeTruthy()
    expect(screen.getByText(/Wax the chain/)).toBeTruthy()
  })

  it('shows the note entered with a change', () => {
    const work = operation(1, {
      kind: 'work',
      target: { kind: 'part', id: 'chain' },
      data: { reason: 'Squeaked in the rain' } as never,
    })
    render(<ChangePreviewContent zone="UTC" targetLabel={() => 'Chain'} preview={preview([work])} />)
    expect(screen.getByText('Squeaked in the rain')).toBeTruthy()
  })

  it('names both time zones of a change and what it does to recorded days', () => {
    const change = operation(1, {
      kind: 'zone',
      target: { kind: 'account', id: '' },
      data: { zone: 'Europe/Vienna' },
    })
    render(<ChangePreviewContent zone="UTC" preview={preview([change])} />)
    expect(screen.getByText('Workshop time zone · UTC → Europe/Vienna')).toBeVisible()
    expect(screen.getByText(/^Recorded times stay the same, but the calendar day/)).toBeVisible()
  })

  it('shows the values of an opening balance', () => {
    const opening = operation(1, {
      kind: 'opening',
      target: { kind: 'part', id: 'chain' },
      data: { balances: { distance_m: 620_500 }, estimated: true },
    })
    render(<ChangePreviewContent zone="UTC" preview={preview([opening])} />)
    expect(screen.getByText('620.5 km')).toBeVisible()
    expect(screen.getByText('These values are estimates')).toBeVisible()
  })
})
