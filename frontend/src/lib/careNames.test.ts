import { beforeEach, expect, it } from 'vitest'
import type { WorkshopView } from '@/api/workshopTypes'
import { i18n } from '@/i18n/i18n'
import { careName, localizeCareNames } from './careNames'

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

const name = (item: { id?: string; key?: string; name: string }) => careName(item, i18n.t, i18n.language)

it('shows the name of a catalog default in the display language, whichever language it was created in', async () => {
  expect(name({ key: 'wax', name: 'Wax' })).toBe('Wachsen')
  expect(name({ key: 'wax', name: 'Farter' })).toBe('Wachsen')
  await i18n.changeLanguage('it')
  expect(name({ key: 'wax', name: 'Wachsen' })).toBe('Sciolinare')
})

it('leaves names of the own choice as written', () => {
  expect(name({ key: 'wax', name: 'Wax before the race' })).toBe('Wax before the race')
  expect(name({ name: 'Wax' })).toBe('Wax')
})

it('covers tasks, reminders and recorded operations of a view', () => {
  const wax = { id: 'wax', key: 'wax', name: 'Wax' }
  const view = {
    items: [{ name: 'Wax', care: { definitions: [wax], series: null }, notices: { first: wax, rows: null } }],
    notices: { rows: [wax] },
    operations: [{ id: 'op', kind: 'service', data: { service: { task: wax } } }],
    measurementSeries: { wax },
  } as unknown as WorkshopView
  const shown = localizeCareNames(view, i18n.t, i18n.language)
  expect(shown.items[0].care?.definitions?.[0].name).toBe('Wachsen')
  expect(shown.items[0].notices?.first?.name).toBe('Wachsen')
  expect(shown.items[0].name).toBe('Wax')
  expect(shown.notices?.rows?.[0].name).toBe('Wachsen')
  expect(shown.operations[0].data?.service).toEqual({ task: { ...wax, name: 'Wachsen' } })
  expect(shown.measurementSeries?.wax.name).toBe('Wachsen')
})
