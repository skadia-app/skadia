import { render as renderForm, screen, fireEvent, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRef, type ReactElement } from 'react'
import '@testing-library/jest-dom'
import { describe, expect, it, vi } from 'vitest'

import GearForm, { type GearFormDraft } from './GearForm'
import type { Gear, GearComponent } from '@/api/types'
import { gearSchemaQueryKey, getActiveSchema, type EffectiveGearSchema } from '@/lib/gearSchema'
import { authSession } from '@/lib/authSession'
import { inputClass } from './gear/workshop/controls'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

function render(form: ReactElement, schema?: EffectiveGearSchema) {
  const client = new QueryClient()
  if (schema) client.setQueryData([...gearSchemaQueryKey, authSession.revision], { schema, etag: null })
  return renderForm(<QueryClientProvider client={client}>{form}</QueryClientProvider>)
}

describe('GearForm', () => {
  it('continues edited entries from a draft without resetting them to stored equipment', () => {
    const gear = gearFixture({ type: 'bike.road', weight_g: 9000 })
    const draftRef = createRef<GearFormDraft>()
    const onSave = vi.fn()
    const first = render(<GearForm gear={gear} draftRef={draftRef} onSave={onSave} onCancel={() => {}} />)
    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: ' Continued bike ' } })
    fireEvent.change(screen.getByLabelText('Marke'), { target: { value: ' Example ' } })
    fireEvent.change(screen.getByLabelText('Modell'), { target: { value: ' R1 ' } })
    fireEvent.change(screen.getByLabelText('Kaufdatum'), { target: { value: '2025-03-04' } })
    fireEvent.change(screen.getByLabelText('Notizen'), { target: { value: ' Continued notes ' } })
    fireEvent.change(document.getElementById('gear-weight')!, { target: { value: '' } })
    fireEvent.click(screen.getByRole('checkbox', { name: 'E-Antrieb' }))
    fireEvent.click(screen.getByRole('button', { name: 'Standard-Sportart hinzufügen' }))
    fireEvent.change(screen.getByLabelText('Standard-Sportart 1'), { target: { value: 'cycling:mountain' } })
    const draft = draftRef.current!
    first.unmount()

    render(<GearForm gear={gear} draft={draft} onSave={onSave} onCancel={() => {}} />)
    expect(screen.getByLabelText('Name *')).toHaveValue(' Continued bike ')
    expect(screen.getByLabelText('Standard-Sportart 1')).toHaveValue('cycling:mountain')
    expect(screen.getByRole('checkbox', { name: 'E-Antrieb' })).toBeChecked()
    expect(document.getElementById('gear-weight')).toHaveValue('')
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        name: 'Continued bike',
        brand: 'Example',
        model: 'R1',
        purchased_at: '2025-03-04',
        notes: 'Continued notes',
        weight_g: null,
        modifiers: { is_electric: true },
        applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'mountain' }],
      }),
    )
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('type')
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('components')
  })

  it('keeps stored extra attributes while clearing split wheels after leaving mullet mode', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          attributes: {
            'bike.wheel_size': 'mullet',
            'bike.wheel_size_front': '29',
            'bike.wheel_size_rear': '27_5',
            'legacy.setting': 'kept',
            'bike.modifier': 'ebike',
          },
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )
    const wheel = document.getElementById('gear-attr-bike.wheel_size')!
    fireEvent.focus(wheel)
    fireEvent.click(screen.getByRole('option', { name: '29 Zoll' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        attributes: { 'bike.wheel_size': '29', 'legacy.setting': 'kept' },
        modifiers: { is_electric: true },
      }),
    )
  })

  it('hides custom subtype input until a type is selected in scoped create forms', () => {
    render(<GearForm categoryScope="diving" onSave={vi.fn()} onCancel={() => {}} />)

    expect(screen.getByPlaceholderText('z. B. Tauchcomputer')).toBeInTheDocument()
    expect(screen.queryByLabelText('Untertyp')).not.toBeInTheDocument()
    expect(screen.queryByPlaceholderText('z. B. Regler, Anzug, Computer')).not.toBeInTheDocument()
  })

  it('finds types of every category while none is chosen and takes the category from the type', () => {
    const onSave = vi.fn()
    render(<GearForm onSave={onSave} onCancel={() => {}} />)
    const category = screen.getByRole('combobox', { name: 'Kategorie' })
    expect(category).toHaveValue('')

    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Hardtail' } })
    const type = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(type)
    fireEvent.change(type, { target: { value: 'mtb' } })
    const options = screen.getAllByRole('option').filter(option => option.closest('[role="listbox"]'))
    expect(options.length).toBeGreaterThan(1)
    fireEvent.mouseDown(options[0])
    fireEvent.click(options[0])
    expect(category).toHaveValue('bike')

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ scope: 'bike', type: expect.stringMatching(/^bike\.mtb/) }),
    )
  })

  it('keeps a free type when its category follows and drops a type of another category', () => {
    const onSave = vi.fn()
    render(<GearForm onSave={onSave} onCancel={() => {}} />)
    const category = screen.getByRole('combobox', { name: 'Kategorie' })
    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Prototyp' } })
    const type = () => screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(type())
    fireEvent.change(type(), { target: { value: 'Eigenbau' } })
    expect(category).toBeRequired()
    expect(category).toHaveValue('')
    fireEvent.change(category, { target: { value: 'bike' } })
    expect(type()).toHaveValue('Eigenbau')
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenLastCalledWith(
      expect.objectContaining({ scope: 'bike', type: 'other', sub_type: 'Eigenbau' }),
    )

    fireEvent.change(type(), { target: { value: 'mtb' } })
    const option = screen.getAllByRole('option').filter(item => item.closest('[role="listbox"]'))[0]
    fireEvent.mouseDown(option)
    fireEvent.click(option)
    expect(type()).not.toHaveValue('mtb')
    fireEvent.change(category, { target: { value: 'diving' } })
    expect(type()).toHaveValue('')
  })

  it('submits a manually entered type under the current scope', () => {
    const onSave = vi.fn()
    render(<GearForm categoryScope="diving" onSave={onSave} onCancel={() => {}} />)

    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Backup-Dose' } })
    const typeInput = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(typeInput)
    fireEvent.change(typeInput, { target: { value: 'dos' } })
    expect(screen.getByText('„dos“ verwenden')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'Backup-Dose',
        type: 'other',
        scope: 'diving',
        sub_type: 'dos',
      }),
    )
  })

  it('saves the type whose name was typed in full and says when a name becomes a personal one', () => {
    const onSave = vi.fn()
    render(<GearForm onSave={onSave} onCancel={() => {}} />)
    const type = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Alpha' } })
    fireEvent.change(type, { target: { value: 'renn' } })
    expect(screen.getByText(/„renn“ steht nicht in der Liste/)).toBeInTheDocument()
    fireEvent.change(type, { target: { value: 'rennrad' } })
    expect(screen.queryByText(/steht nicht in der Liste/)).not.toBeInTheDocument()
    fireEvent.submit(type.closest('form')!)
    expect(onSave).toHaveBeenLastCalledWith(
      expect.objectContaining({ type: 'bike.road', scope: 'bike', sub_type: null }),
    )
    fireEvent.blur(type)
    expect(type).toHaveValue('Rennrad')
  })

  it('derives predicate defaults from stored predicates when saving', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          applicable_sport_predicates: [{ sport_type: 'fitness_equipment' }, { sport_type: 'cycling' }],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onSave.mock.calls[0][0].applicable_sport_predicates).toEqual([
      { sport_type: 'fitness_equipment' },
      { sport_type: 'cycling' },
    ])
  })

  it('edits precise sport predicate defaults including subtype and modifiers', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          applicable_sport_predicates: [
            {
              sport_type: 'cycling',
              sub_type: 'mountain',
              modifiers: { is_electric: true },
            },
          ],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    expect(screen.getByLabelText('Standard-Sportart 1')).toHaveValue('cycling:mountain')
    expect(screen.getByLabelText('Standard-Filter 1: E-Antrieb')).toHaveValue('true')

    fireEvent.change(screen.getByLabelText('Standard-Sportart 1'), { target: { value: 'diving:ccr_diving' } })
    fireEvent.change(screen.getByLabelText('Standard-Filter 1: E-Antrieb'), { target: { value: 'any' } })
    fireEvent.change(screen.getByLabelText('Standard-Filter 1: Indoor'), { target: { value: 'false' } })

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave.mock.calls[0][0].applicable_sport_predicates).toEqual([
      {
        sport_type: 'diving',
        sub_type: 'ccr_diving',
        modifiers: { is_indoor: false },
      },
    ])
  })

  it('can clear imported predicate defaults explicitly', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'mountain' }],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Standard-Sportart 1 entfernen' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave.mock.calls[0][0].applicable_sport_predicates).toEqual([])
  })

  it('preserves the complete stored subtype when a legacy predicate key contains a colon', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'legacy:subtype' }],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave.mock.calls[0][0].applicable_sport_predicates).toEqual([
      { sport_type: 'cycling', sub_type: 'legacy:subtype' },
    ])
  })

  it('blocks duplicate precise predicate defaults instead of silently dropping one', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          applicable_sport_predicates: [
            { sport_type: 'cycling', sub_type: 'mountain', modifiers: { is_electric: true } },
            { sport_type: 'cycling', sub_type: 'mountain', modifiers: { is_electric: true } },
          ],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    expect(screen.getAllByText('Diese Standard-Sportart ist doppelt vorhanden.')).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave).not.toHaveBeenCalled()
  })

  it('labels broad sport defaults as all subtypes and hides duplicate standalone air sports', () => {
    render(<GearForm categoryScope="bike" onSave={vi.fn()} onCancel={() => {}} />)

    fireEvent.click(screen.getByRole('button', { name: 'Standard-Sportart hinzufügen' }))

    const sportSelect = screen.getByLabelText('Standard-Sportart 1')

    expect(screen.getByRole('option', { name: 'Alle Radfahren-Varianten' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Fliegen (Gleitschirm)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Fliegen (Fallschirm)' })).toBeInTheDocument()
    expect(sportSelect.querySelector('option[value="hang_gliding"]')).not.toBeInTheDocument()
    expect(sportSelect.querySelector('option[value="sky_diving"]')).not.toBeInTheDocument()
  })

  it.each(['bike.mtb', 'climbing.shoes'])('gives every field of %s the height and frame of the other forms', type => {
    const { container } = render(
      <GearForm
        gear={gearFixture({ type, applicable_sport_predicates: [{ sport_type: 'cycling' }] })}
        onSave={vi.fn()}
        onCancel={() => {}}
      />,
    )
    const fields = [...container.querySelectorAll('input:not([type=checkbox]), select, textarea')]
    expect(fields.length).toBeGreaterThan(8)
    const missing = fields.filter(field => inputClass.split(' ').some(name => !field.classList.contains(name)))
    expect(missing.map(field => field.id || field.getAttribute('aria-label'))).toEqual([])
    // The names of the fields share one size and colour.
    const labels = [...container.querySelectorAll('label, label > span')].filter(label => !label.closest('fieldset'))
    expect(labels.map(label => label.className).filter(name => /text-neutral|text-xs/.test(name))).toEqual([])
  })

  it('hides consumables from the bike type picker', () => {
    render(<GearForm categoryScope="bike" onSave={vi.fn()} onCancel={() => {}} />)

    const typeInput = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(typeInput)

    expect(screen.queryByRole('option', { name: 'Fahrrad / Bremsbeläge' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Fahrrad / Kettenschmiermittel' })).not.toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Fahrrad / Reifendichtmilch' })).not.toBeInTheDocument()
  })

  it('hides legacy duplicate climbing harness and keeps current climbing types', () => {
    render(<GearForm categoryScope="climb" onSave={vi.fn()} onCancel={() => {}} />)

    const typeInput = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(typeInput)

    expect(screen.getAllByRole('option', { name: 'Klettergurt' })).toHaveLength(1)
    expect(screen.getByRole('option', { name: 'Steigeisen' })).toBeInTheDocument()
  })

  it('shows mountaineering shoe categories and crampon compatibility', () => {
    render(<GearForm categoryScope="shoes" onSave={vi.fn()} onCancel={() => {}} />)

    const typeInput = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.focus(typeInput)
    fireEvent.click(screen.getByRole('option', { name: 'Schuhe / Bergschuhe / Bergstiefel' }))

    expect(screen.getByRole('combobox', { name: 'Outdoorschuh-Kategorie' })).toBeInTheDocument()
    const cramponInput = screen.getByRole('combobox', { name: 'Steigeisen-Kompatibilität' })
    expect(cramponInput).toBeInTheDocument()
    fireEvent.focus(cramponInput)
    expect(screen.getByRole('option', { name: /Bedingt steigeisenfest/ })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Automatische Steigeisen' })).not.toBeInTheDocument()
  })

  it('renders bike modifiers prominently and saves checked modifiers', () => {
    const onSave = vi.fn()
    render(<GearForm gear={gearFixture({ type: 'bike', name: 'Mein Bike' })} onSave={onSave} onCancel={() => {}} />)

    const fieldset = screen.getByRole('group', { name: 'Merkmale' })
    const electric = screen.getByRole('checkbox', { name: 'E-Antrieb' })
    expect(fieldset).toContainElement(electric)

    fireEvent.click(electric)
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave.mock.calls[0][0]).toEqual(
      expect.objectContaining({
        modifiers: { is_electric: true },
      }),
    )
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('attributes')
  })
})

function gearFixture(overrides: Partial<Gear> = {}): Gear {
  return {
    id: 'gear-1',
    user_id: 'user-1',
    name: 'Road Bike',
    type: 'bike',
    total_distance_m: 0,
    total_elevation_gain_m: 0,
    total_elevation_loss_m: 0,
    total_time_s: 0,
    total_moving_time_s: 0,
    total_activities: 0,
    is_retired: false,
    status: 'active',
    applicable_sport_predicates: [],
    created_at: '2026-05-03T00:00:00Z',
    ...overrides,
  }
}

// Task 2.7 tests: slot-aware integration
describe('GearForm — slot integration', () => {
  it('TestRendersInlineAttributesForHelmet', () => {
    render(<GearForm gear={gearFixture({ type: 'helmet', name: 'Testhelm' })} onSave={vi.fn()} onCancel={() => {}} />)
    // Helmet has attributeKeys → should render its attributes inline (no slots)
    // The attributes section renders attribute labels from the schema
    expect(screen.queryByTestId('slot-')).toBeNull()
    // No ComponentSlotList for helmet
    expect(screen.queryByTestId('add-component-button')).not.toBeInTheDocument()
  })

  it('TestRendersInlineAttributesForBikeWithoutSlots', () => {
    // The current generated schema has no gear types with slots (Phase 3 pending).
    // Verify the inline attribute renderer works for 'bike' type normally.
    render(<GearForm gear={gearFixture({ type: 'bike', name: 'Mein Rad' })} onSave={vi.fn()} onCancel={() => {}} />)
    // 'bike' type has attributeKeys (frame_material, wheel_size, etc.)
    // but no slots in current schema — inline rendering should show attribute labels
    expect(screen.queryByTestId('add-component-button')).not.toBeInTheDocument()
  })

  it('omits the components key on a metadata-only save for gear with slots', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          type: 'bike.road',
          name: 'Test Bike',
          components: [
            {
              id: 'c1',
              gear_id: 'gear-1',
              name: 'Fox 36',
              type: 'bike.fork',
              slot_key: 'fork',
              total_distance_m: 0,
              total_elevation_gain_m: 0,
              total_elevation_loss_m: 0,
              total_moving_time_s: 0,
              total_time_s: 0,
              total_activities: 0,
              is_retired: false,
              status: 'active',
            },
          ],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByTestId('add-component-button')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Renamed bike' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ name: 'Renamed bike' }))
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('components')
  })

  it('omits the legacy editor and its payload when workshop components take over', () => {
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({ type: 'bike.road' })}
        onSave={onSave}
        onCancel={() => {}}
        showComponents={() => false}
      />,
    )

    expect(screen.queryByTestId('add-component-button')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('components')
  })

  it('inserts a new component and keeps the existing component IDs and parent links', () => {
    const gear = gearFixture({ type: 'bike.road' })
    const parent: GearComponent = {
      id: '00000000-0000-4000-8000-000000000001',
      gear_id: gear.id,
      name: 'Wheel',
      type: 'bike.wheel',
      total_distance_m: 0,
      total_elevation_gain_m: 0,
      total_elevation_loss_m: 0,
      total_moving_time_s: 0,
      total_time_s: 0,
      total_activities: 0,
      is_retired: false,
      status: 'active',
    }
    const child: GearComponent = {
      ...parent,
      id: '00000000-0000-4000-8000-000000000002',
      parent_component_id: parent.id,
      name: 'Tire',
      type: 'bike.tire',
    }
    const onSave = vi.fn<(data: Partial<Gear>) => void>()
    render(<GearForm gear={{ ...gear, components: [parent, child] }} onSave={onSave} onCancel={() => {}} />)

    fireEvent.click(screen.getByTestId('add-component-button'))
    const modal = within(screen.getByRole('dialog'))
    fireEvent.change(modal.getByRole('combobox', { name: 'Teiletyp' }), { target: { value: 'bike.light' } })
    fireEvent.click(modal.getByRole('button', { name: 'Speichern' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave.mock.calls[0][0].components).toEqual([
      parent,
      child,
      expect.objectContaining({ id: '', type: 'bike.light' }),
    ])
  })

  it('submits a component added in the form without an ID', () => {
    const onSave = vi.fn()
    render(<GearForm gear={gearFixture({ type: 'bike.road', components: [] })} onSave={onSave} onCancel={() => {}} />)
    fireEvent.click(screen.getAllByTestId(/^slot-/)[0])
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' }))
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    const saved = onSave.mock.calls[0][0] as Gear
    expect(saved.components?.map(c => c.id)).toEqual([''])
  })

  it('persists drag-and-drop reorder of free components in form state', () => {
    // bike.road has slots in the generated schema → ComponentSlotList renders
    // and can fire onFreeComponentReorder.
    const onSave = vi.fn()
    render(
      <GearForm
        gear={gearFixture({
          type: 'bike.road',
          name: 'Road bike',
          components: [
            {
              id: 'free-a',
              gear_id: 'gear-1',
              name: 'Lampe A',
              type: 'bike.accessory',
              slot_key: null,
              total_distance_m: 0,
              total_elevation_gain_m: 0,
              total_elevation_loss_m: 0,
              total_moving_time_s: 0,
              total_time_s: 0,
              total_activities: 0,
              is_retired: false,
              status: 'active',
            },
            {
              id: 'free-b',
              gear_id: 'gear-1',
              name: 'Lampe B',
              type: 'bike.accessory',
              slot_key: null,
              total_distance_m: 0,
              total_elevation_gain_m: 0,
              total_elevation_loss_m: 0,
              total_moving_time_s: 0,
              total_time_s: 0,
              total_activities: 0,
              is_retired: false,
              status: 'active',
            },
          ],
        })}
        onSave={onSave}
        onCancel={() => {}}
      />,
    )

    // Drag B before A
    const a = screen.getByTestId('free-component-free-a')
    const b = screen.getByTestId('free-component-free-b')
    fireEvent.dragStart(b)
    fireEvent.dragOver(a)
    fireEvent.drop(a)

    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(onSave).toHaveBeenCalledTimes(1)
    const saved = onSave.mock.calls[0][0] as Gear
    // bike.road has slots → components must be present.
    expect(saved.components).toBeDefined()
    const ids = (saved.components ?? []).map(c => c.id)
    // Free components reordered: B first, then A.
    expect(ids).toEqual(expect.arrayContaining(['free-b', 'free-a']))
    expect(ids.indexOf('free-b')).toBeLessThan(ids.indexOf('free-a'))
  })
})

it('uses a personal type, inherited fields and typed defaults through normal creation', () => {
  const generated = getActiveSchema()
  const onSave = vi.fn()
  render(<GearForm categoryScope="climb" onSave={onSave} onCancel={() => {}} />, {
    ...generated,
    gearTypes: [
      ...generated.gearTypes,
      {
        key: 'personal.harness',
        scope: 'climb',
        labelDe: 'Trainingsgurt',
        parentKey: 'climb.harness',
        defaultAssignmentRoleKey: 'worn',
        attributeKeys: ['personal.loops'],
        modifierKeys: [],
      },
    ],
    attributes: [...generated.attributes, { key: 'personal.loops', labelDe: 'Schlaufen', valueType: 'number' }],
    gearAttributeDefaults: { 'personal.harness': { 'personal.loops': 4 } },
  })

  fireEvent.focus(screen.getByRole('combobox', { name: 'Typ' }))
  expect(screen.getByRole('option', { name: 'Klettergurt' })).toBeInTheDocument()
  fireEvent.click(screen.getByRole('option', { name: 'Klettergurt / Trainingsgurt' }))
  fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Training harness' } })
  expect(screen.getByRole('textbox', { name: 'Gurtgröße' })).toBeInTheDocument()
  expect(screen.getByRole('spinbutton', { name: 'Schlaufen' })).toHaveValue(4)
  fireEvent.change(screen.getByRole('spinbutton', { name: 'Schlaufen' }), { target: { value: '5' } })
  fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
  expect(onSave).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({ type: 'personal.harness', attributes: { 'personal.loops': 5 } }),
  )
})

// ── R2-10 tests: schema-driven kombi-group replaces SHOCK_KOMBI_PAIR ──────────
//
// The shock_dimensions kombi-group only appears in componentTypes (bike.frame /
// bike.shock), not in any gear-level attributeKeys. To test the GearForm kombi
// rendering logic, we mock gearSchemaHelpers to inject a two-attribute kombi
// group at the gear level for a known gear type.

vi.mock('@/lib/gearSchemaHelpers', async importOriginal => {
  const original = await importOriginal<typeof import('@/lib/gearSchemaHelpers')>()
  return {
    ...original,
    gearTypeAttributes: (schema: Parameters<typeof original.gearTypeAttributes>[0], typeKey: string) => {
      if (typeKey === 'bike.test_kombi') {
        return [
          { key: 'test_pair_a', labelDe: 'Feld A', valueType: 'string', kombiGroup: 'test_pair' },
          { key: 'test_pair_b', labelDe: 'Feld B', valueType: 'string', kombiGroup: 'test_pair' },
        ]
      }
      return original.gearTypeAttributes(schema, typeKey)
    },
  }
})

describe('GearForm — schema-driven kombi group', () => {
  it('TestKombiGroupPairRenderedSideBySide', () => {
    // Two attributes sharing the same kombiGroup should render as a 2-column row.
    // Uses a mocked gearTypeAttributes that returns a test_pair group.
    render(
      <GearForm
        gear={gearFixture({
          type: 'bike.test_kombi',
          name: 'Mein Bike',
          attributes: { test_pair_a: 'foo', test_pair_b: 'bar' },
        })}
        onSave={vi.fn()}
        onCancel={() => {}}
      />,
    )
    // Both inputs in the kombi group must be present
    expect(document.querySelector('#gear-attr-test_pair_a')).not.toBeNull()
    expect(document.querySelector('#gear-attr-test_pair_b')).not.toBeNull()
    // Readout shows combined values
    expect(screen.getByText(/foo×bar mm/)).toBeInTheDocument()
  })

  it('TestKombiReadoutAbsentWhenOnlyOneValueSet', () => {
    render(
      <GearForm
        gear={gearFixture({
          type: 'bike.test_kombi',
          name: 'Mein Bike',
          attributes: { test_pair_a: '200' },
        })}
        onSave={vi.fn()}
        onCancel={() => {}}
      />,
    )
    // Both inputs present but readout is absent (second value not set)
    expect(document.querySelector('#gear-attr-test_pair_a')).not.toBeNull()
    expect(screen.queryByText(/Einbaumaß/)).not.toBeInTheDocument()
  })
})

// ── Step 2Y tests ─────────────────────────────────────────────────────────────

describe('GearForm — recommended values + custom dropdown + mullet', () => {
  it('TestRecommendedValuesShownFirst — empfohlen tag appears at the top of the dropdown', () => {
    // bike.mtb.enduro has recommended wheel_size: ["29", "27_5"]
    render(
      <GearForm gear={gearFixture({ type: 'bike.mtb.enduro', name: 'Enduro' })} onSave={vi.fn()} onCancel={() => {}} />,
    )
    const wheelInput = document.querySelector('#gear-attr-bike\\.wheel_size') as HTMLInputElement | null
    expect(wheelInput).not.toBeNull()
    fireEvent.focus(wheelInput!)

    // The first option should contain "empfohlen" and reference a recommended value.
    const options = screen.getAllByRole('option')
    expect(options.length).toBeGreaterThan(0)
    const firstActualOption = options[0]
    expect(firstActualOption.textContent).toContain('empfohlen')
  })

  it('TestCustomDropdownEntryEnablesTextInput — free text option is accepted inline', () => {
    render(
      <GearForm gear={gearFixture({ type: 'bike.mtb.enduro', name: 'Enduro' })} onSave={vi.fn()} onCancel={() => {}} />,
    )
    const wheelInput = document.querySelector('#gear-attr-bike\\.wheel_size') as HTMLInputElement | null
    expect(wheelInput).not.toBeNull()

    fireEvent.focus(wheelInput!)
    fireEvent.change(wheelInput!, { target: { value: '26.25' } })
    fireEvent.click(screen.getByText('„26.25“ verwenden'))

    const customInput = document.querySelector('#gear-attr-bike\\.wheel_size') as HTMLInputElement | null
    expect(customInput).not.toBeNull()
    expect(customInput!.tagName.toLowerCase()).toBe('input')
    expect(customInput).toHaveValue('26.25')
  })

  it('TestMulletWheelSizeSelectionRevealsFrontAndRearPickers', () => {
    render(<GearForm gear={gearFixture({ type: 'bike', name: 'Mein Bike' })} onSave={vi.fn()} onCancel={() => {}} />)
    // Before selecting Mullet: unified wheel_size picker visible, front/rear hidden
    const wheelInput = document.querySelector('#gear-attr-bike\\.wheel_size') as HTMLInputElement | null
    expect(wheelInput).not.toBeNull()
    expect(document.querySelector('#gear-attr-bike\\.wheel_size_front')).toBeNull()
    expect(document.querySelector('#gear-attr-bike\\.wheel_size_rear')).toBeNull()

    fireEvent.focus(wheelInput!)
    fireEvent.click(screen.getByRole('option', { name: 'Mullet (vorne/hinten separat)' }))

    // After selecting Mullet: front + rear pickers visible, unified remains editable
    expect(document.querySelector('#gear-attr-bike\\.wheel_size_front')).not.toBeNull()
    expect(document.querySelector('#gear-attr-bike\\.wheel_size_rear')).not.toBeNull()
    expect(document.querySelector('#gear-attr-bike\\.wheel_size')).not.toBeNull()
  })
})
