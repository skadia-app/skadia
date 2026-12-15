import { describe, expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import { displaySystemTagName, displayTagDescription, displayTagName } from './i18nDisplay'

describe('displaySystemTagName', () => {
  it('localizes legacy weather tag names and running-distance tags', async () => {
    await i18n.changeLanguage('es')

    expect(displaySystemTagName('bewölkt', i18n.t)).toBe('nublado')
    expect(displaySystemTagName('sonnig', i18n.t)).toBe('soleado')
    expect(displaySystemTagName('Regen', i18n.t)).toBe('lluvia')
    expect(displaySystemTagName('Schnee', i18n.t)).toBe('nieve')
    expect(displaySystemTagName('Nebel', i18n.t)).toBe('niebla')
    expect(displaySystemTagName('Gewitter', i18n.t)).toBe('tormenta')
    expect(displaySystemTagName('Halbmarathon', i18n.t)).toBe('Media maratón')
    expect(displaySystemTagName('Marathon', i18n.t)).toBe('Maratón')
    expect(displaySystemTagName('Ultramarathon', i18n.t)).toBe('Ultramaratón')
  })

  it('keeps unknown user tag names unchanged', async () => {
    await i18n.changeLanguage('fr')

    expect(displaySystemTagName('Berg-Hütte', i18n.t)).toBe('Berg-Hütte')
  })
})

describe('displayTagName and displayTagDescription', () => {
  it('resolves localized labels and descriptions via system_code across all 5 locales', async () => {
    await i18n.changeLanguage('en')
    expect(displayTagName({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe('Race')
    expect(displayTagDescription({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe(
      'Activity marked as a race.',
    )
    expect(displayTagName({ name: 'manuell', is_system: true, system_code: 'manual_entry' }, i18n.t)).toBe('Manual')
    expect(displayTagName({ name: 'CustomAlias', is_system: true, system_code: 'is_commute' }, i18n.t)).toBe('Commute')
    expect(displayTagName({ name: 'CustomAlias', is_system: true, system_code: 'is_virtual' }, i18n.t)).toBe('Virtual')
    expect(displayTagName({ name: 'CustomAlias', is_system: true, system_code: 'is_electric' }, i18n.t)).toBe('E-Bike')
    expect(displayTagName({ name: 'CustomAlias', is_system: true, system_code: 'exclude_from_heatmap' }, i18n.t)).toBe(
      'Exclude from heatmap',
    )
    expect(displayTagName({ name: 'CustomAlias', is_system: true, system_code: 'weather_rain' }, i18n.t)).toBe('rain')
    expect(
      displayTagDescription(
        {
          name: 'CustomAlias',
          is_system: true,
          system_code: 'weather_rain',
          description: 'Automatisch erkannt aus Wetterdaten',
        },
        i18n.t,
      ),
    ).toBe('Activity in rain.')

    await i18n.changeLanguage('de')
    expect(displayTagName({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe('Wettkampf')
    expect(displayTagName({ name: 'manuell', is_system: true, system_code: 'manual_entry' }, i18n.t)).toBe('Manuell')

    await i18n.changeLanguage('fr')
    expect(displayTagName({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe('Compétition')
    expect(displayTagName({ name: 'manuell', is_system: true, system_code: 'manual_entry' }, i18n.t)).toBe('Manuel')

    await i18n.changeLanguage('it')
    expect(displayTagName({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe('Gara')
    expect(displayTagName({ name: 'manuell', is_system: true, system_code: 'manual_entry' }, i18n.t)).toBe('Manuale')

    await i18n.changeLanguage('es')
    expect(displayTagName({ name: 'Wettkampf', is_system: true, system_code: 'race' }, i18n.t)).toBe('Competición')
    expect(displayTagName({ name: 'manuell', is_system: true, system_code: 'manual_entry' }, i18n.t)).toBe('Manual')
  })

  it('does not hijack custom tags that share legacy system names and preserves user descriptions', async () => {
    await i18n.changeLanguage('en')

    expect(displayTagName({ name: 'Wettkampf', is_system: false, system_code: null }, i18n.t)).toBe('Wettkampf')
    expect(displayTagName({ name: 'Wettkampf' }, i18n.t)).toBe('Wettkampf')
    expect(displayTagName({ name: 'Regen', is_system: false }, i18n.t)).toBe('Regen')

    expect(
      displayTagDescription(
        { name: 'Wettkampf', is_system: true, system_code: 'race', description: 'Club races only' },
        i18n.t,
      ),
    ).toBe('Club races only')
    expect(
      displayTagDescription({ name: 'Wettkampf', is_system: true, system_code: 'race', description: '' }, i18n.t),
    ).toBe('')
    expect(
      displayTagDescription(
        { name: 'Alpen-Tour', is_system: false, system_code: null, description: 'Mountain pass ride' },
        i18n.t,
      ),
    ).toBe('Mountain pass ride')
  })
})
