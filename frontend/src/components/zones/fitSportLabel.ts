import type { SportZones } from '@/api/trainingZones'
import type { SupportedLanguage } from '@/i18n/languages'
import { modifierLabel } from '@/lib/sportModifiers'
import { normalizeSportTuple, sportDetailLabel } from '@/lib/sportTaxonomy'

/**
 * The name of a FIT sport and sub-sport that zones are stored for. FIT knows
 * e-biking as a sport of its own, here it is cycling with electric assist. A
 * sub-sport without a name of its own still differs from the sport.
 */
export function fitSportLabel(
  zones: Pick<SportZones, 'sport_type' | 'sub_type' | 'sub_sport'>,
  language: SupportedLanguage,
): string {
  const { sportType, subType, modifiers } = normalizeSportTuple(zones.sport_type, zones.sub_type)
  const parent = sportDetailLabel(sportType, null, language)
  let label = sportDetailLabel(sportType, subType, language)
  if (zones.sub_sport !== 0 && label === parent) {
    label = `${parent} (${zones.sub_type === 'generic' ? zones.sub_sport : zones.sub_type.replaceAll('_', ' ')})`
  }
  return modifiers.isElectric ? `${label} · ${modifierLabel('is_electric', language)}` : label
}
