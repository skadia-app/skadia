import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { createPortal } from 'react-dom'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopRow, WorkshopView } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { useWorkshopEditors, type WorkshopEditorsInput } from './WorkshopEditors'
import { useWorkshopLinks } from './workshopLinks'

const { records, start, partEditor, equipmentEditor, careDialog, applyTemplate, review } = vi.hoisted(() => ({
  // The part the part editor's change keeps working on, e.g. the replacement of a swap.
  review: {
    target: { kind: 'part', localRef: 'newPart' } as { kind: string; id?: string; localRef?: string },
    followUp: undefined as object | undefined,
  },
  applyTemplate: vi.fn(),
  records: vi.fn(),
  start: vi.fn(),
  partEditor: vi.fn(),
  equipmentEditor: vi.fn(),
  careDialog: vi.fn(),
}))

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('./useRecords', async importOriginal => ({
  ...(await importOriginal<typeof import('./useRecords')>()),
  useRecords: records,
}))
vi.mock('./WorkshopConfirmation', () => ({
  useConfirmation: () => ({ start, confirmation: <div data-testid="confirmation" /> }),
}))
vi.mock('./catalog/useCatalogAddition', () => ({ useCatalogAddition: () => vi.fn() }))
vi.mock('./editor/PartEditorHost', () => ({
  PartEditorHost: (props: {
    intent: string
    at: string
    row?: WorkshopRow
    onReview: (changes: unknown[], context: object) => void
  }) => {
    partEditor(props)
    const context = { intent: props.intent, source: props.row, target: review.target }
    return (
      <button type="button" onClick={() => props.onReview([{ kind: 'part' }], context)}>
        part editor {props.intent}
      </button>
    )
  },
}))
vi.mock('./equipment/EquipmentEditor', () => ({
  EquipmentEditor: (props: { intent: string; onReview: (changes: unknown[], context?: object) => void }) => {
    equipmentEditor(props)
    const context = props.intent === 'create' ? { gearRef: 'equipment', followUp: review.followUp } : undefined
    return (
      <button type="button" onClick={() => props.onReview([{ kind: 'gear' }], context)}>
        equipment editor {props.intent}
      </button>
    )
  },
}))
vi.mock('./apply/ApplyTemplate', () => ({
  ApplyTemplate: (props: { onReview: (changes: unknown[], target?: object) => void }) => {
    applyTemplate(props)
    return (
      <button type="button" onClick={() => props.onReview([{ kind: 'apply' }], { kind: 'gear', id: 'other-bike' })}>
        apply template
      </button>
    )
  },
}))
vi.mock('./editor/AttachPart', () => ({
  AttachPart: (props: { assembly: WorkshopRow; onChoose: (part: WorkshopRow) => void }) => (
    <button type="button" onClick={() => props.onChoose(spare)}>
      choose for {props.assembly.name}
    </button>
  ),
}))
vi.mock('./maintenance/Maintenance', () => ({
  EditorDialog: (props: { editor: { kind: string } }) => {
    careDialog(props)
    return <div>care editor {props.editor.kind}</div>
  },
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

const where = { state: 'active', free: false, active: true, reminders: true } as const
const row = (kind: string, id: string, name: string): WorkshopRow => ({
  target: { kind, id },
  name,
  typeKey: kind === 'gear' ? 'bike' : 'bike.chain',
  review: 'none',
  today: where,
  at: where,
  totals: {},
  lifetime: {},
})
const bike = row('gear', 'bike', 'Trail bike')
const chain = row('part', 'chain', 'Chain #3')
const spare = row('part', 'spare', 'Spare chain')
const sealant = { ...row('part', 'sealant', 'Sealant'), typeKey: 'bike.tubeless_sealant' }
const view = {
  revision: 'r1',
  zone: 'UTC',
  now: '2026-03-02T10:00:00Z',
  asOf: '2026-03-02T10:00:00Z',
} as WorkshopView

/** The confirmation gets the state the editor opened with. */
const opened = expect.objectContaining({ revision: 'r1' })

function Host(props: Partial<WorkshopEditorsInput>) {
  const links = useWorkshopLinks('bike')
  const editors = useWorkshopEditors({ view, gearRow: bike, rows: [chain], links, ...props })
  const { pathname, search } = useLocation()
  return (
    <>
      <p data-testid="path">{pathname}</p>
      <p data-testid="search">{search}</p>
      <button type="button" onClick={() => editors.open('swap', chain)}>
        swap
      </button>
      <button type="button" onClick={() => editors.open('service', chain, 'task-1')}>
        service
      </button>
      <button type="button" onClick={() => editors.open('interval', chain)}>
        interval
      </button>
      <button type="button" onClick={() => editors.open('backdate', chain)}>
        backdate
      </button>
      <button type="button" onClick={() => editors.openEquipment('create')}>
        create
      </button>
      <button type="button" onClick={() => editors.open('backdate', spare)}>
        backdate spare
      </button>
      <button type="button" onClick={() => editors.openEquipment('status', 'stored')}>
        status
      </button>
      <button type="button" onClick={() => editors.onRetroactive({ target: bike.target, at: '2026-01-05T08:30:00Z' })}>
        retroactive gear
      </button>
      <button
        type="button"
        onClick={() =>
          editors.onRetroactive({
            target: chain.target,
            at: '2026-01-05T00:00:00Z',
            interval: {
              recorded: { partId: 'chain', gearId: 'bike', slot: 'chain', start: '2026-01-05T00:00:00Z' },
            } as never,
          })
        }
      >
        retroactive mounting
      </button>
      <button type="button" onClick={() => editors.openTemplate({ key: 'trail-kit' } as never)}>
        template
      </button>
      <button type="button" onClick={() => editors.open('attach', chain)}>
        attach
      </button>
      <button type="button" onClick={() => editors.open('detach', chain)}>
        detach
      </button>
      <button type="button" onClick={() => editors.open('reactivate', spare)}>
        reactivate
      </button>
      <button type="button" onClick={() => editors.open('mount', spare)}>
        mount
      </button>
      <button type="button" onClick={() => editors.open('position', { ...chain, today: { ...where, gearId: 'bike' } })}>
        position
      </button>
      <button type="button" onClick={() => editors.open('work', sealant)}>
        refill
      </button>
      <button type="button" onClick={() => editors.open('swap', sealant)}>
        renew
      </button>
      <button type="button" onClick={() => editors.open('swap', sealant, undefined, { typeKey: 'bike.tube' })}>
        tube
      </button>
      <button type="button" onClick={() => editors.openCare({ kind: 'point', target: chain.target, seriesId: 's1' })}>
        reading
      </button>
      {editors.element}
    </>
  )
}

function show(props: Partial<WorkshopEditorsInput> = {}) {
  return render(
    <MemoryRouter initialEntries={['/gear/bike?period=thisYear']}>
      <Host {...props} />
    </MemoryRouter>,
  )
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
  review.target = { kind: 'part', localRef: 'newPart' }
  records.mockImplementation((_query, enabled: boolean) => ({
    view: enabled ? { items: [bike, chain, spare] } : undefined,
    pending: false,
    failed: false,
    more: false,
    load: vi.fn(),
    retry: vi.fn(),
  }))
})

describe('useWorkshopEditors', () => {
  it('loads the complete inventory only while an editor is open', () => {
    const inventory = () => records.mock.calls.filter(([query]) => query.view === 'inventory').at(-1)
    show()
    expect(inventory()).toEqual([{ view: 'inventory', mount: 'all', detail: true }, false, true])
    fireEvent.click(screen.getByRole('button', { name: 'swap' }))
    expect(inventory()).toEqual([{ view: 'inventory', mount: 'all', detail: true }, true, true])
  })

  it('offers to load the inventory again in place of an editor that cannot choose from it', () => {
    const retry = vi.fn()
    records.mockImplementation(() => ({ pending: false, failed: true, more: false, load: vi.fn(), retry }))
    show()
    fireEvent.click(screen.getByRole('button', { name: 'swap' }))
    expect(partEditor).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('alert')).getByRole('button'))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('goes on from a taken position with the swap of the part there', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'swap' }))
    act(() => partEditor.mock.lastCall?.[0].onSwap(spare, chain))
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({
      intent: 'swap',
      row: { target: spare.target },
      initialReplacement: 'chain',
    })
  })

  it('opens the part editor with equipment and parts split and confirms through the host', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'swap' }))
    expect(screen.getByRole('heading', { name: 'Swap' })).toBeInTheDocument()
    const props = partEditor.mock.lastCall?.[0]
    expect(props.intent).toBe('swap')
    expect(props.row.target).toEqual(chain.target)
    expect(props.gearId).toBe('bike')
    expect(props.equipment.map((item: WorkshopRow) => item.name)).toEqual(['Trail bike'])
    expect(props.inventory.map((item: WorkshopRow) => item.name)).toEqual(['Chain #3', 'Spare chain'])
    expect(Date.parse(props.at)).not.toBeNaN()

    fireEvent.click(screen.getByRole('button', { name: 'part editor swap' }))
    expect(start.mock.lastCall?.slice(0, 3)).toEqual([[{ kind: 'part' }], expect.any(Function), opened])
    expect(screen.getByTestId('confirmation')).toBeInTheDocument()
    // The form stays open behind the confirmation and closes once committed.
    act(() => start.mock.lastCall?.[1]())
    expect(screen.queryByRole('button', { name: 'part editor swap' })).not.toBeInTheDocument()
  })

  it('moves the part panel from a swapped-out part to its replacement once the swap is committed', () => {
    const search = () => new URLSearchParams(screen.getByTestId('search').textContent ?? '')
    const swap = (initial: string, result: object) => {
      const view = render(
        <MemoryRouter initialEntries={[initial]}>
          <Host />
        </MemoryRouter>,
      )
      fireEvent.click(screen.getByRole('button', { name: 'swap' }))
      fireEvent.click(screen.getByRole('button', { name: 'part editor swap' }))
      act(() => start.mock.lastCall?.[1](result))
      const component = search().get('component')
      view.unmount()
      return component
    }
    // A new replacement is named by the server's reference for it.
    expect(swap('/gear/bike?component=chain', { references: { newPart: { kind: 'part', id: 'new-chain' } } })).toBe(
      'new-chain',
    )
    // A replacement from the stock keeps its id.
    review.target = { kind: 'part', id: 'spare' }
    expect(swap('/gear/bike?component=chain', { references: {} })).toBe('spare')
    // A fill that is only discarded leaves nothing to show: the panel closes.
    review.target = { kind: 'part', id: 'chain' }
    expect(swap('/gear/bike?component=chain', { references: {} })).toBeNull()
    // A panel showing another part stays where it is.
    review.target = { kind: 'part', id: 'spare' }
    expect(swap('/gear/bike?component=other', { references: {} })).toBe('other')
  })

  it('stacks an editor above the full-screen detail sheet that opened it', () => {
    function Sheet({ onOpen }: { onOpen: () => void }) {
      return createPortal(
        <div role="dialog" aria-label="part sheet" className="fixed inset-0 z-50">
          <button type="button" onClick={onOpen}>
            swap from sheet
          </button>
        </div>,
        document.body,
      )
    }
    function Page() {
      const links = useWorkshopLinks('bike')
      const editors = useWorkshopEditors({ view, gearRow: bike, rows: [chain], links })
      const [sheet, setSheet] = useState(false)
      return (
        <main>
          <button type="button" onClick={() => setSheet(true)}>
            open sheet
          </button>
          {editors.element}
          {sheet && <Sheet onOpen={() => editors.open('swap', chain)} />}
        </main>
      )
    }
    const { container } = render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'open sheet' }))
    fireEvent.click(screen.getByRole('button', { name: 'swap from sheet' }))
    const sheet = screen.getByRole('dialog', { name: 'part sheet' })
    const editor = screen.getByRole('dialog', { name: 'Swap' })
    // Both are fixed layers of the same depth: the later one in the document wins.
    expect(container.contains(editor)).toBe(false)
    expect(sheet.compareDocumentPosition(editor) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(editor.closest('[role="dialog"]')?.parentElement).toBe(document.body)
  })

  it('logs maintenance with its cost', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'service' }))
    expect(careDialog.mock.lastCall?.[0].props.renderCostFields).toEqual(expect.any(Function))
  })

  it('routes service and interval intents to the care editors', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'service' }))
    expect(careDialog.mock.lastCall?.[0].editor).toEqual({ kind: 'event', target: chain.target, taskId: 'task-1' })
    expect(careDialog.mock.lastCall?.[0].props.rows.map((item: WorkshopRow) => item.name)).toEqual([
      'Trail bike',
      'Chain #3',
    ])
    fireEvent.click(screen.getByRole('button', { name: 'interval' }))
    expect(careDialog.mock.lastCall?.[0].editor).toEqual({ kind: 'task', target: chain.target })

    const onCommitted = vi.fn()
    careDialog.mock.lastCall?.[0].props.onReview([{ kind: 'service' }], onCommitted)
    act(() => start.mock.lastCall?.[1]())
    expect(onCommitted).toHaveBeenCalled()
  })

  it('reaches the chosen part from pages that list no rows of their own, such as the parts stock', () => {
    show({ gearRow: undefined, rows: [] })
    for (const intent of ['service', 'interval']) {
      fireEvent.click(screen.getByRole('button', { name: intent }))
      expect(careDialog.mock.lastCall?.[0].props.rows).toEqual([chain])
    }
  })

  it('mounts a chosen stored part in an assembly through the transfer editor', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'attach' }))
    expect(screen.getByRole('heading', { name: 'Attach part' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'choose for Chain #3' }))
    const props = partEditor.mock.lastCall?.[0]
    expect(props.intent).toBe('transfer')
    expect(props.row.target).toEqual(spare.target)
    expect(props.initialParent).toBe('part:chain')
  })

  it('detaches with a storage move, reactivates and opens single care editors', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'detach' }))
    expect(screen.getByRole('heading', { name: 'Detach from stored part' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0].intent).toBe('store')
    fireEvent.click(screen.getByRole('button', { name: 'reactivate' }))
    expect(screen.getByRole('heading', { name: 'Back to storage' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0].intent).toBe('reactivate')
    fireEvent.click(screen.getByRole('button', { name: 'mount' }))
    expect(screen.getByRole('heading', { name: 'Mount' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'transfer', row: { target: spare.target } })
    // A part without a position takes one where it is mounted.
    fireEvent.click(screen.getByRole('button', { name: 'position' }))
    expect(screen.getByRole('heading', { name: 'Assign position' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'transfer', initialParent: 'gear:bike' })
    // Work on a sealant is named as the refill it is.
    fireEvent.click(screen.getByRole('button', { name: 'refill' }))
    expect(screen.getByRole('heading', { name: 'Top up Tubeless sealant' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0].intent).toBe('work')
    // Swapping a fill is named as the renewal it is.
    fireEvent.click(screen.getByRole('button', { name: 'renew' }))
    expect(screen.getByRole('heading', { name: 'Replace fill' })).toBeInTheDocument()
    expect(partEditor.mock.lastCall?.[0].intent).toBe('swap')
    // The heading follows when the form goes on to topping up instead.
    act(() => partEditor.mock.lastCall?.[0].onMode('work'))
    expect(screen.getByRole('heading', { name: 'Top up Tubeless sealant' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'tube' }))
    expect(screen.getByRole('heading', { name: 'Fit Tube' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'reading' }))
    expect(careDialog.mock.lastCall?.[0].editor).toEqual({ kind: 'point', target: chain.target, seriesId: 's1' })
  })

  it('starts a past entry at the shown instant and keeps that time in the chosen editor', () => {
    show({ asOf: '2026-02-01T23:59:59Z' })
    fireEvent.click(screen.getByRole('button', { name: 'backdate' }))
    expect(screen.getByRole('heading', { name: 'Add a past operation' })).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Effective time' })).toHaveValue('original')
    expect(screen.getByText(/Feb 1, 2026/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Put in storage' }))
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'store', at: '2026-02-01T23:59:59Z' })
  })

  it('takes a past entry at any time the user enters', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'backdate' }))
    fireEvent.change(screen.getByLabelText('Date'), { target: { value: '' } })
    expect(screen.getByRole('button', { name: 'Put in storage' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Log maintenance' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Date'), { target: { value: '2026-01-20' } })
    fireEvent.change(screen.getByLabelText('Time'), { target: { value: '09:15' } })
    fireEvent.click(screen.getByRole('button', { name: 'Put in storage' }))
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'store', at: '2026-01-20T09:15:00.000Z' })
  })

  it('lets the user move a past entry away from the entry it was opened from', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'retroactive gear' }))
    fireEvent.change(screen.getByRole('combobox', { name: 'Effective time' }), { target: { value: 'date' } })
    fireEvent.change(screen.getByLabelText('Date'), { target: { value: '2025-12-24' } })
    fireEvent.change(screen.getByLabelText('Time'), { target: { value: '12:00' } })
    fireEvent.click(screen.getByRole('button', { name: 'Change status' }))
    expect(equipmentEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'status', at: '2025-12-24T12:00:00.000Z' })
  })

  it('gives the editor of a past change what was mounted then', () => {
    const earlier = { ...chain, at: { ...where, gearId: 'other' } }
    records.mockImplementation((query, enabled: boolean) => ({
      view: enabled ? { revision: 'r1', items: query.asOf ? [bike, earlier] : [bike, chain, spare] } : undefined,
      pending: false,
      failed: false,
      retry: vi.fn(),
    }))
    show({ asOf: '2026-01-05T10:00:00Z' })
    fireEvent.click(screen.getByRole('button', { name: 'backdate' }))
    fireEvent.click(screen.getByRole('button', { name: 'Put in storage' }))
    expect(partEditor.mock.lastCall?.[0]).toMatchObject({
      at: '2026-01-05T10:00:00Z',
      pastAt: '2026-01-05T10:00:00Z',
      row: { at: { gearId: 'other' } },
      waiting: false,
    })
    expect(partEditor.mock.lastCall?.[0].inventory).toHaveLength(1)
  })

  it('records or corrects a mounting from a past entry on a part, with the part in the title', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'backdate' }))
    fireEvent.click(screen.getByRole('button', { name: 'Add past mounting' }))
    expect(screen.getByRole('dialog', { name: 'Add past mounting: Chain #3' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'retroactive mounting' }))
    fireEvent.click(screen.getByRole('button', { name: 'Correct this mounting' }))
    const dialog = screen.getByRole('dialog', { name: 'Correct mounting: Chain #3' })
    expect(dialog).toHaveTextContent('Recorded: Trail bike, Jan 5, 2026 – Today')
  })

  it('offers the common start for a past entry on the equipment', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'retroactive gear' }))
    fireEvent.click(screen.getByRole('button', { name: 'Set the start for several parts' }))
    expect(screen.getByRole('dialog', { name: 'Set start: Trail bike' })).toBeInTheDocument()
  })

  it('offers equipment changes for a past entry on the equipment', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'retroactive gear' }))
    fireEvent.click(screen.getByRole('button', { name: 'Change status' }))
    expect(equipmentEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'status', at: '2026-01-05T08:30:00Z' })
  })

  it('offers logging maintenance in the past on a part, preset to the shown instant', () => {
    show({ asOf: '2026-02-01T23:59:59Z' })
    fireEvent.click(screen.getByRole('button', { name: 'backdate' }))
    fireEvent.click(screen.getByRole('button', { name: 'Log maintenance' }))
    expect(careDialog.mock.lastCall?.[0].editor).toEqual({
      kind: 'event',
      target: chain.target,
      presetTime: { at: '2026-02-01T23:59:59Z' },
    })
    expect(screen.queryByRole('heading', { name: 'Add a past operation' })).not.toBeInTheDocument()
  })

  it('offers logging maintenance in the past on the equipment, keeping an anchor', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'retroactive gear' }))
    fireEvent.click(screen.getByRole('button', { name: 'Log maintenance' }))
    expect(careDialog.mock.lastCall?.[0].editor).toEqual({
      kind: 'event',
      target: bike.target,
      presetTime: { at: '2026-01-05T08:30:00Z' },
    })
  })

  it('offers past maintenance for a spare part the page does not list', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'backdate spare' }))
    fireEvent.click(screen.getByRole('button', { name: 'Log maintenance' }))
    expect(careDialog.mock.lastCall?.[0].props.rows).toContainEqual(spare)
  })

  it('opens the equipment editor with the requested status', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'status' }))
    expect(equipmentEditor.mock.lastCall?.[0]).toMatchObject({ intent: 'status', status: 'stored', zone: 'UTC' })
    fireEvent.click(screen.getByRole('button', { name: 'equipment editor status' }))
    expect(start).toHaveBeenCalledWith([{ kind: 'gear' }], expect.any(Function), opened)
  })

  it('applies a template with the inventory split and confirms through the host', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'template' }))
    const props = applyTemplate.mock.lastCall?.[0]
    expect(props.template).toEqual({ key: 'trail-kit' })
    expect(props.equipment.map((item: WorkshopRow) => item.name)).toEqual(['Trail bike'])
    expect(props.inventory.map((item: WorkshopRow) => item.name)).toEqual(['Chain #3', 'Spare chain'])
    expect(Date.parse(props.at)).not.toBeNaN()
    fireEvent.click(screen.getByRole('button', { name: 'apply template' }))
    expect(start).toHaveBeenCalledWith([{ kind: 'apply' }], expect.any(Function), opened)
    act(() => start.mock.lastCall?.[1]({ references: { templateRoot: { kind: 'gear', id: 'new-bike' } } }))
    expect(screen.queryByRole('button', { name: 'apply template' })).not.toBeInTheDocument()
    expect(screen.getByTestId('path')).toHaveTextContent('/gear/new-bike')
  })

  it('opens a new assembly a template built, or else what it was applied to', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'template' }))
    fireEvent.click(screen.getByRole('button', { name: 'apply template' }))
    act(() => start.mock.lastCall?.[1]({ references: { templateRoot: { kind: 'part', id: 'new-wheel' } } }))
    expect(screen.getByTestId('path')).toHaveTextContent(/^\/gear$/)
    expect(screen.getByTestId('search')).toHaveTextContent('component=new-wheel')

    fireEvent.click(screen.getByRole('button', { name: 'template' }))
    fireEvent.click(screen.getByRole('button', { name: 'apply template' }))
    act(() => start.mock.lastCall?.[1]({ references: {} }))
    expect(screen.getByTestId('path')).toHaveTextContent('/gear/other-bike')
  })

  describe('after new equipment was saved', () => {
    const created = { kind: 'gear', id: 'new-bike' }
    function create(followUp?: object) {
      review.followUp = followUp
      show()
      fireEvent.click(screen.getByRole('button', { name: 'create' }))
      fireEvent.click(screen.getByRole('button', { name: 'equipment editor create' }))
      expect(screen.getByTestId('path')).toHaveTextContent('/gear/bike')
      act(() => start.mock.lastCall?.[1]({ references: { equipment: created } }))
      expect(screen.queryByRole('button', { name: 'equipment editor create' })).not.toBeInTheDocument()
    }

    it('opens its page', () => {
      create()
      expect(screen.getByTestId('path')).toHaveTextContent('/gear/new-bike')
    })

    it('applies the chosen template to it first, and still opens it when that is cancelled', () => {
      const newBike = { ...bike, target: created, name: 'New bike' }
      records.mockReturnValue({ view: { items: [bike, newBike] }, pending: false, failed: false })
      create({ kind: 'template', key: 'bike' })
      const props = applyTemplate.mock.lastCall?.[0]
      expect(props).toMatchObject({ fresh: true, target: { target: created }, template: { key: 'bike' } })
      expect(screen.getByTestId('path')).toHaveTextContent('/gear/bike')
      act(() => props.onCancel())
      expect(screen.getByTestId('path')).toHaveTextContent('/gear/new-bike')
    })

    it('goes on to building a template from other equipment', () => {
      create({ kind: 'capture' })
      expect(screen.getByTestId('path')).toHaveTextContent(/^\/gear$/)
      expect(screen.getByTestId('search')).toHaveTextContent('tab=templates')
    })
  })
})
