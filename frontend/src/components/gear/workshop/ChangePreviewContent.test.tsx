import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopOperation, WorkshopPreview } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { ChangePreviewContent } from './ChangePreviewContent'

vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  const note = { key: 'personal.note', labelDe: 'Notiz', labels: { de: 'Notiz', en: 'Note' }, valueType: 'string' }
  return {
    ...(await importOriginal<typeof import('@/lib/gearSchema')>()),
    useGearSchema: () => ({ ...gearSchema, attributes: [...gearSchema.attributes, note] }),
  }
})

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
  it('names both conflicting parts and carriers for the overlap even without a possible answer', () => {
    const target = { kind: 'part', id: 'target-id' }
    render(
      <ChangePreviewContent
        zone="UTC"
        preview={{
          ...preview([]),
          names: {
            [target.id]: { name: 'Trigger' },
            'other-id': { name: 'Shift lever' },
            'parent-id': { name: 'Flat bar' },
            'other-parent-id': { name: 'Drop bar' },
            'bike-id': { name: 'Road bike' },
          },
          issues: [
            {
              key: 'collision',
              code: 'bikeConflict',
              severity: 'blocking',
              target,
              parameters: {
                other: 'other-id',
                parentId: 'parent-id',
                otherParentId: 'other-parent-id',
                gearId: 'bike-id',
                position: 'shift_lever_right',
                start: '2026-04-01T00:00:00Z',
                end: '2026-05-01T00:00:00Z',
              },
            },
          ],
        }}
      />,
    )
    expect(screen.getByText('Trigger on Flat bar (Road bike)')).toBeInTheDocument()
    expect(screen.getByText('Shift lever on Drop bar (Road bike)')).toBeInTheDocument()
    expect(screen.getByText('Position concerned · Right shifter')).toBeInTheDocument()
    expect(screen.getByText('Apr 1, 2026 – May 1, 2026')).toBeInTheDocument()
    expect(screen.queryByText(/shift_lever_right|other-id/)).toBeNull()
  })

  it('states that a dated position clarification keeps the part on its carrier', () => {
    const target = { kind: 'part', id: 'lever-id' }
    render(
      <ChangePreviewContent
        zone="UTC"
        preview={{
          ...preview([
            operation(1, {
              kind: 'move',
              target,
              data: {
                moves: [
                  {
                    partId: target.id,
                    parentId: 'bar-id',
                    slot: 'Controls',
                    bikePosition: 'shift_lever_left',
                    positionReason: 'precision',
                  },
                ],
              },
            }),
          ]),
          names: { [target.id]: { name: 'Trigger' }, 'bar-id': { name: 'Flat bar' } },
        }}
      />,
    )
    expect(
      screen.getByText('Clarify the position of Trigger on Flat bar · Controls · Left shifter'),
    ).toBeInTheDocument()
    expect(screen.getByText('Apr 1, 2026, 07:30 AM')).toBeInTheDocument()
  })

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

  it('shows the last use of merged equipment on its day in the workshop zone', () => {
    const record = (id: string) => ({
      target: { kind: 'gear', id },
      name: id,
      totals: {},
      lastUsedAt: '2026-04-01T11:30:00Z',
    })
    const merge = {
      source: record('old'),
      primary: record('kept'),
      sharedActivities: 0,
      moved: {},
      keepsAlias: true,
    } as unknown as WorkshopPreview['merge']
    render(
      <ChangePreviewContent
        zone="Pacific/Kiritimati"
        mergeNames={{ source: 'Old', primary: 'Kept' }}
        preview={{ ...preview([]), merge }}
      />,
    )
    expect(screen.getAllByText('Apr 2, 2026')).toHaveLength(2)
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

  it('lists the issues of the change and leaves earlier ones to the review unless they block', () => {
    const issue = (key: string, code: string, scope: 'change' | 'existing', severity = 'warning') => ({
      key,
      code,
      scope,
      severity,
      target: { kind: 'part', id: key },
    })
    const labels: Record<string, string> = { new: 'New tyre', old: 'Old brake', stuck: 'Stuck chain' }
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={target => labels[target.id]}
        preview={{
          // The change moves the brake that already lacked a position.
          ...preview([
            operation(1, {
              kind: 'move',
              target: { kind: 'gear', id: 'bike' },
              data: { moves: [{ partId: 'old', gearId: 'bike' }] },
            }),
          ]),
          issues: [
            issue('new', 'chooseSlot', 'change'),
            issue('old', 'chooseSlot', 'existing'),
            issue('stuck', 'invalidParent', 'existing', 'blocking'),
            issue('speed', 'unknownSpeed', 'existing'),
          ],
        }}
      />,
    )
    const listed = within(screen.getByRole('list', { name: 'Issues and notices' }))
    expect(listed.getByText(/New tyre/)).toBeTruthy()
    expect(listed.queryByText(/Old brake/)).toBeNull()
    expect(listed.getByText(/Stuck chain/)).toBeTruthy()
    // The review groups positions per equipment, so the hint names no number.
    expect(screen.getByText('Earlier notices are listed under “Check assignments”.')).toBeTruthy()
  })

  it('does not point to the review for earlier notices about equipment or parts the change leaves alone', () => {
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        preview={{
          ...preview([
            operation(1, {
              kind: 'move',
              target: { kind: 'part', id: 'chain-a' },
              data: { moves: [{ partId: 'chain-a', gearId: 'bike', slot: 'chain' }, { partId: 'chain-b' }] },
            }),
          ]),
          issues: [
            // Another wheel of the account still lacks a position; the review lists it, but this change is not about it.
            {
              key: 'wheel',
              code: 'chooseSlot',
              scope: 'existing',
              severity: 'warning',
              target: { kind: 'part', id: 'wheel' },
            },
          ],
        }}
      />,
    )
    expect(screen.queryByText(/Earlier notices/)).toBeNull()
  })

  it('points to the review only for earlier notices it lists', () => {
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        preview={{
          ...preview([]),
          issues: [
            {
              key: 'speed',
              code: 'unknownSpeed',
              scope: 'existing',
              severity: 'warning',
              target: { kind: 'part', id: 'chain' },
            },
          ],
        }}
      />,
    )
    expect(screen.queryByText(/Review/)).toBeNull()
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

  it('names the recorded entry a change would invalidate', () => {
    const issue = {
      key: 'dep',
      code: 'dependentOperation',
      severity: 'blocking',
      target: { kind: 'part', id: 'chain' },
      parameters: { operationId: 'op-9', reason: 'share has no opening', kind: 'share', at: '2026-05-03T08:00:00Z' },
    }
    render(
      <ChangePreviewContent
        zone="Europe/Berlin"
        targetLabel={() => 'Chain #12'}
        preview={{ ...preview([]), issues: [issue] }}
      />,
    )
    const item = screen.getByRole('listitem')
    expect(item).toHaveTextContent('Requires resolution · Chain #12')
    expect(item).toHaveTextContent('A later recorded entry builds on the current state')
    expect(item).toHaveTextContent(/Affected entry: Previous usage · .*2026/)
    // The server's reason is English diagnostics and stays out of the text.
    expect(item).not.toHaveTextContent('share has no opening')
  })

  it('tells several status changes that prevent a merge apart', () => {
    const issues = ['2026-05-03T08:00:00Z', '2026-06-04T08:00:00Z'].map((at, i) => ({
      key: `status-${i}`,
      code: 'mergeStatusHistory',
      severity: 'blocking',
      target: { kind: 'gear', id: 'bike' },
      parameters: { operationId: `op-${i}`, kind: 'status', at },
    }))
    render(<ChangePreviewContent zone="UTC" targetLabel={() => 'Road 2'} preview={{ ...preview([]), issues }} />)
    const [first, second] = screen.getAllByRole('listitem')
    expect(first).toHaveTextContent(/Affected entry: .+ · .*May.*2026/)
    expect(second).toHaveTextContent(/Affected entry: .+ · .*Jun.*2026/)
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

  it('names what the page does not show with the names of the preview', () => {
    const mount = operation(1, {
      kind: 'mount',
      target: { kind: 'part', id: 'brake' },
      data: { moves: [{ partId: 'brake', gearId: 'tourer' }] } as never,
    })
    const issue = { key: 'i', code: 'mountOverlap', severity: 'confirm', target: { kind: 'part', id: 'brake' } }
    render(
      <ChangePreviewContent
        zone="UTC"
        preview={{
          ...preview([mount]),
          issues: [issue as never],
          names: { brake: { name: 'Front brake' }, tourer: { name: 'Tourer' } },
        }}
      />,
    )
    expect(screen.getByText(/Front brake.*Tourer/)).toBeTruthy()
    expect(screen.getAllByText(/· Front brake/).length).toBeGreaterThan(0)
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

  it('names the used field whose kind cannot change and a part that uses it', () => {
    const issue = {
      key: 'field',
      code: 'fieldInUse',
      severity: 'blocking',
      target: { kind: 'part', id: 'chain' },
      parameters: { field: 'personal.note' },
    }
    render(
      <ChangePreviewContent zone="UTC" targetLabel={() => 'Chain'} preview={{ ...preview([]), issues: [issue] }} />,
    )
    const item = screen.getByRole('listitem')
    expect(item).toHaveTextContent('Chain')
    expect(item).toHaveTextContent('recorded values that do not fit the new field type')
    expect(within(item).getByText('Note')).toBeInTheDocument()
  })

  it('names the recorded mounting a backdated one meets, with its place and period', () => {
    const issue = {
      key: 'met',
      code: 'mountShortens',
      severity: 'warning',
      target: { kind: 'part', id: 'pedals' },
      parameters: {
        partId: 'pedals',
        gearId: 'tourer',
        start: '2026-06-01T08:00:00Z',
        end: '2026-08-01T08:00:00Z',
        until: '2026-08-01T08:00:00Z',
      },
    }
    const names = { pedals: { name: 'Pedals' }, tourer: { name: 'Tourer' } }
    render(<ChangePreviewContent zone="UTC" preview={{ ...preview([]), issues: [issue], names }} />)
    const item = screen.getByRole('listitem')
    expect(item).toHaveTextContent(/Affected entry: Tourer · Jun 1, 2026.* – Aug 1, 2026/)
    expect(item).toHaveTextContent(/The new mounting lasts until Aug 1, 2026/)
  })

  it('tells how long a recorded mounting lasts that ends differently because of the change', () => {
    const issue = (key: string, until?: string, resumes?: string) => ({
      key,
      code: 'mountChanges',
      severity: 'warning',
      target: { kind: 'part', id: key },
      parameters: {
        partId: key,
        gearId: 'tourer',
        start: '2026-06-01T08:00:00Z',
        end: '2026-08-01T08:00:00Z',
        until,
        resumes,
      },
    })
    const names = {
      front: { name: 'Front' },
      rear: { name: 'Rear' },
      spare: { name: 'Spare' },
      late: { name: 'Late' },
      gap: { name: 'Gap' },
      tourer: { name: 'Tourer' },
    }
    render(
      <ChangePreviewContent
        zone="UTC"
        preview={{
          ...preview([]),
          issues: [
            issue('front', '2026-07-01T08:00:00Z'),
            issue('rear'),
            issue('spare', '2026-06-01T08:00:00Z'),
            issue('late', '2026-06-01T08:00:00Z', '2026-07-15T08:00:00Z'),
            issue('gap', '2026-07-01T08:00:00Z', '2026-07-15T08:00:00Z'),
          ],
          names,
        }}
      />,
    )
    const [front, rear, spare, late, gap] = screen.getAllByRole('listitem')
    expect(front).toHaveTextContent(/Front.*Tourer · Jun 1, 2026.*This mounting then lasts until Jul 1, 2026/)
    expect(rear).toHaveTextContent(/Rear.*This mounting then continues without an end/)
    expect(spare).toHaveTextContent(/Spare.*This mounting then no longer applies/)
    expect(late).toHaveTextContent(/Late.*This mounting then only applies from Jul 15, 2026/)
    expect(gap).toHaveTextContent(/Gap.*This mounting then lasts until Jul 1, 2026.*applies again from Jul 15, 2026/)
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
