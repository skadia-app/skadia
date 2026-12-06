import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { getRouteModifierLabels } from '../routeModifierLabels'

describe('route modifier labels', () => {
  it('uses the neutral electric-drive label for route-level is_electric', () => {
    expect(getRouteModifierLabels().is_electric).toBe('E-Antrieb')
    expect(Object.values(getRouteModifierLabels())).not.toContain('E-Bike')
  })

  it('follows the active language', async () => {
    await i18n.changeLanguage('en')
    expect(getRouteModifierLabels().is_electric).not.toBe('E-Antrieb')
  })
})
