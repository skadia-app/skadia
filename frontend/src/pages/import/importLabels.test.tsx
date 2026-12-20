import { describe, expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import { importJobErrorLabel } from './importLabels'

describe('importJobErrorLabel', () => {
  it('explains how to retry an import with unreadable privacy zones', async () => {
    await i18n.changeLanguage('en')
    const message = importJobErrorLabel('privacy_zones: privacy zones not recognized', i18n.t.bind(i18n))
    expect(message).toContain('Activities were not imported')
    expect(message).toContain('get a new export')
  })
})
