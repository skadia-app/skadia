import { fireEvent, render, screen } from '@testing-library/react'
import type { PartsProps } from '../Parts'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { detailHead, detailProps, workshopRow } from '@/test/workshopDetailFixtures'
import { EquipmentComponents } from './EquipmentComponents'

const { parts, partDetail } = vi.hoisted(() => ({ parts: vi.fn(), partDetail: vi.fn() }))
vi.mock('../Parts', () => ({
  Parts: (props: PartsProps) => {
    const maintenance = props.maintenanceFor?.(props.view?.items ?? [])
    parts({ ...props, maintenance })
    return <div>{props.renderDetail?.('chain', vi.fn(), false, vi.fn(), maintenance?.get('chain'))}</div>
  },
}))
vi.mock('./UnprovenParts', () => ({ UnprovenParts: () => null }))
vi.mock('../PartDetail', () => ({ PartDetail: (props: unknown) => partDetail(props) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const chain = workshopRow('part', 'chain', 'Chain #3', {
  care: {
    tasks: [
      {
        id: 'lube',
        target: { kind: 'part', id: 'chain' },
        oneOff: false,
        since: '2026-01-01T00:00:00Z',
        state: 'due',
        primary: 0,
      },
    ],
    definitions: [
      { id: 'lube', name: 'Lube', start: '2026-01-01T00:00:00Z', zone: 'UTC', target: { kind: 'part', id: 'chain' } },
    ],
    measurements: null,
    forecasts: null,
    series: null,
  },
})

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
  partDetail.mockReturnValue(null)
})

describe('EquipmentComponents', () => {
  it('lists the parts of the equipment and opens the selected part with the editor host', () => {
    const props = detailProps({ rows: [chain] })
    props.links.partId = 'chain'
    const names = new Map([['bike', 'Trail bike']])
    render(<EquipmentComponents {...props} equipmentNames={names} />)
    const list = parts.mock.lastCall?.[0]
    expect(list.query).toEqual({ view: 'equipment', gear: 'bike' })
    expect(list.view.items).toEqual([chain])
    expect(list.view.gear).toBe(detailHead.gear)
    expect(list.selectedPartId).toBe('chain')
    expect(list.onChange).toBe(props.editors.open)
    expect(list.equipmentNames).toBe(names)
    list.onSelect('spare')
    expect(props.links.edit).toHaveBeenCalledWith({ component: 'spare' })
    list.onSelect(null)
    expect(props.links.edit).toHaveBeenLastCalledWith({ component: null })

    const maintenance = list.maintenance.get('chain')
    expect(maintenance.tasks.map((task: { label: string }) => task.label)).toEqual(['Lube'])
    maintenance.tasks[0].onOpen()
    expect(props.links.openNotice).toHaveBeenCalledWith(expect.objectContaining({ id: 'lube', gearId: 'bike' }))

    const detail = partDetail.mock.lastCall?.[0]
    expect(detail).toMatchObject({ partId: 'chain', onChange: props.editors.open, equipmentNames: names })
    expect(detail.maintenance).toBe(maintenance)
  })

  it('shows a thumbnail for parts with a photo and none without', () => {
    render(<EquipmentComponents {...detailProps({ rows: [chain] })} equipmentNames={new Map()} />)
    const renderImage = parts.mock.lastCall?.[0].renderImage
    expect(renderImage(chain)).toBeUndefined()
    const withPhoto = renderImage({ ...chain, photoDocumentId: 'photo-1' })
    expect(withPhoto.props).toMatchObject({ documentId: 'photo-1', alt: 'Chain #3' })
  })

  it('offers equipment without parts the templates of its type and a part from storage', () => {
    const bike = workshopRow('gear', 'bike', 'Trail bike', { typeKey: 'bike.gravel' })
    const props = detailProps({ rows: [], head: { ...detailHead, gear: bike } as never })
    render(<EquipmentComponents {...props} equipmentNames={new Map()} />)
    render(parts.mock.lastCall?.[0].firstParts)
    const [template] = screen.getAllByRole('button', { name: /template$/ })
    fireEvent.click(template)
    expect(props.editors.openTemplate).toHaveBeenCalledWith(expect.objectContaining({ gearType: expect.any(String) }))
    fireEvent.click(screen.getByRole('button', { name: 'Fit a part from storage' }))
    expect(props.editors.open).toHaveBeenCalledWith('attach', bike)

    const past = detailProps({ ...props, selection: { ...props.selection, historical: true } })
    render(<EquipmentComponents {...past} equipmentNames={new Map()} />)
    expect(parts.mock.lastCall?.[0].firstParts).toBeFalsy()
  })

  describe('of equipment that is used as a whole', () => {
    const target = { kind: 'gear', id: 'bike' }
    const shoes = workshopRow('gear', 'bike', 'Road shoes', {
      typeKey: 'shoes.running.road',
      lifetime: { distance_m: { value: 120_000, minimum: 120_000, certainty: 'exact' } } as never,
      care: {
        tasks: [{ id: 'goal', target, oneOff: true, since: '2026-01-01T00:00:00Z', state: 'due', primary: 0 }],
        definitions: [{ id: 'goal', name: 'Goal distance', start: '2026-01-01T00:00:00Z', zone: 'UTC', target }],
        measurements: null,
        forecasts: null,
        series: null,
      },
    })
    const props = (items = 0) =>
      detailProps({ rows: [], head: { ...detailHead, gear: shoes, counts: { items } } as never })

    it('shows usage and goals first and the empty list of parts on request', () => {
      const detail = props()
      render(<EquipmentComponents {...detail} equipmentNames={new Map()} />)
      expect(parts).not.toHaveBeenCalled()
      expect(screen.getByText(/^120/)).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'Log maintenance for Goal distance' }))
      expect(detail.editors.open).toHaveBeenCalledWith('service', shoes, 'goal')
      fireEvent.click(screen.getByRole('button', { name: 'Show parts' }))
      expect(parts).toHaveBeenCalled()
    })

    it('lists the parts once there are some or a link names one', () => {
      const view = render(<EquipmentComponents {...props(1)} equipmentNames={new Map()} />)
      expect(parts).toHaveBeenCalled()
      view.unmount()
      parts.mockClear()
      const linked = props()
      linked.links.partId = 'insole'
      render(<EquipmentComponents {...linked} equipmentNames={new Map()} />)
      expect(parts).toHaveBeenCalled()
    })
  })
})
