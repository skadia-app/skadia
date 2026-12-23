import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { componentTypeAttributes } from '@/lib/gearSchemaHelpers'
import { gearSchema } from '@/lib/generatedGearSchema'
import { defaultsForType } from './defaults'
import { TypeFacts } from './TypeFacts'

it('counts fields and tasks with singular and plural forms', () => {
  const count = (key: string) => ({
    fields: componentTypeAttributes(gearSchema, key).length,
    tasks: defaultsForType(gearSchema, key).tasks?.length ?? 0,
  })
  const single = gearSchema.componentTypes?.find(type => {
    const { fields, tasks } = count(type.key)
    return fields === 1 || tasks === 1
  })
  expect(single).toBeDefined()
  const { fields, tasks } = count(single!.key)
  render(<TypeFacts schema={gearSchema} typeKey={single!.key} />)
  const word = (n: number, one: string, other: string) => `${n} ${n === 1 ? one : other}`
  const en = `${word(fields, 'field', 'fields')} · ${word(tasks, 'task', 'tasks')}`
  const de = `${word(fields, 'Feld', 'Felder')} · ${word(tasks, 'Aufgabe', 'Aufgaben')}`
  expect(screen.getByText(text => text === en || text === de)).toBeTruthy()
})

it('says how each field is entered', () => {
  render(<TypeFacts schema={gearSchema} typeKey="bike.shock" />)
  fireEvent.click(screen.getByText(/ · /))
  expect(screen.getAllByRole('listitem').map(item => item.textContent)).toEqual(
    expect.arrayContaining([expect.stringMatching(/\(psi \/ bar\)/), expect.stringMatching(/lb\/in \/ N\/mm/)]),
  )
  expect(screen.queryByText(/n_per_mm|unit_number|search_enum/)).toBeNull()
})
