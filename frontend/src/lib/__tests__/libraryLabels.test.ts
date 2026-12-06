import { describe, expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import { EXAMPLE_VALUES, LIB_LABELS, getTypeVariables } from '@/lib/libraryLabels'

describe('libraryLabels file schema variables', () => {
  it('exposes activity modifiers with the stable preview token chain', () => {
    expect(getTypeVariables('activity').map(v => v.key)).toContain('{modifiers}')
    expect(EXAMPLE_VALUES['{modifiers}']).toBe('electric_virtual')
  })

  it('translates variable and UI labels on access after a language switch', async () => {
    const germanVariable = getTypeVariables('activity').find(v => v.key === '{year}')?.label
    const germanButton = LIB_LABELS.saveButton
    await i18n.changeLanguage('en')
    expect(getTypeVariables('activity').find(v => v.key === '{year}')?.label).toBe(
      i18n.t('libraryLabels.variables.year'),
    )
    expect(getTypeVariables('activity').find(v => v.key === '{year}')?.label).not.toBe(germanVariable)
    expect(LIB_LABELS.saveButton).toBe(i18n.t('common.save'))
    expect(LIB_LABELS.saveButton).not.toBe(germanButton)
  })
})
