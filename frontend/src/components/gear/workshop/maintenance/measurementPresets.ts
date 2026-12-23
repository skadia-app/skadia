import type { SeriesDefinition } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString } from '@/i18n/localizedString'
import type { MeasurementDefault } from '@/lib/generatedGearSchema'

/** The measurement series that a default of the catalog sets up. */
export function measurementSeries(
  { key, labels, unit, direction, limit }: MeasurementDefault,
  language: SupportedLanguage,
): SeriesDefinition {
  return { key, name: localizeString(labels, language), unit, direction, limit }
}
