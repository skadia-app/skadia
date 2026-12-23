import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { type PlaceRow, knownPositionLabels } from './positionLabels'

const noRows: readonly PlaceRow[] = []

/**
 * Names where a part sits, e.g. "Front tire", so that parts and reminders of the same name stay apart. A place the
 * part's own name already states is left out.
 */
export function usePlaceLabel(rows: readonly PlaceRow[] = noRows) {
  const { i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const label = useMemo(() => knownPositionLabels(rows, schema, language), [rows, schema, language])
  return (position: string | undefined, name = '') => {
    const place = position && label(position)
    return place && !name.toLocaleLowerCase(language).includes(place.toLocaleLowerCase(language)) ? place : undefined
  }
}
