import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel } from '@/lib/gearSchemaHelpers'
import { defaultsFor, partDefaults } from './editor/catalog'
import { partTypeLabel, type WorkshopPartIntent } from './partPresentation'
import type { WorkshopRow } from '@/api/workshop'

/**
 * What a change is called for a part, the same on its page, in menus and as
 * the heading of the editor: a fill is topped up or replaced, single pieces
 * of a set are replaced, and a swap to another type installs that type.
 */
export function usePartActionLabel() {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  return (intent: WorkshopPartIntent, row?: WorkshopRow, typeKey?: string) => {
    if (intent === 'swap' && typeKey && typeKey !== row?.typeKey) {
      const next = schema.componentTypes?.find(item => item.key === typeKey)
      const type = next ? gearSchemaLabel(next, language) : t('workshop.parts.unknownType')
      const fill = partDefaults(schema, typeKey).behavior === 'fill'
      return t(fill ? 'workshop.parts.actions.pour' : 'workshop.parts.actions.install', { type })
    }
    const behavior = row && defaultsFor(schema, row).behavior
    if (row && behavior === 'fill') {
      if (intent === 'swap') return t('workshop.parts.actions.renew')
      if (intent === 'work') return t('workshop.parts.actions.refill', { type: partTypeLabel(schema, row, language) })
    }
    if (behavior === 'set' && intent === 'work') return t('workshop.parts.actions.partial')
    return t(`workshop.parts.actions.${intent}`)
  }
}
