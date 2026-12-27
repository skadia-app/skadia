import { expandCategoryToSportTypes, getVisibleCategories, isCategoryFullyActive } from '@/lib/sportCategoryHelpers'
import type { SportPredicate } from '@/lib/sportSelection'
import { segmentEligibleSelectionKeys } from '@/lib/segmentProjection'
import { sportLabel } from '@/lib/sportTaxonomy'
import type { SupportedLanguage } from '@/i18n/languages'
import { predicatesToKeys } from './segmentEdits'
import type { SegType } from './constants'

/**
 * Names the sports of a segment. Grouped, a complete category is named instead of
 * its sports, as in the selection of the dialog.
 */
export function segmentSportsText(
  predicates: readonly SportPredicate[],
  segType: SegType,
  language: SupportedLanguage,
  texts: { all: string; none: string },
  grouped = true,
): string {
  if (predicates.length === 0) return texts.none
  const names: string[] = []
  const covered = new Set<string>()
  if (grouped) {
    const eligible = segmentEligibleSelectionKeys(segType)
    const keys = predicatesToKeys(predicates) ?? []
    if (eligible.every(key => keys.includes(key))) return texts.all
    const complete = getVisibleCategories(segType, language).filter(category =>
      isCategoryFullyActive(category.key, keys, eligible),
    )
    for (const category of complete) {
      names.push(category.label)
      for (const key of expandCategoryToSportTypes(category.key, eligible)) covered.add(key)
    }
  }
  for (const { sport, sub_type } of predicates) {
    if (covered.has(sport) || (sub_type && covered.has(`${sport}:${sub_type}`))) continue
    names.push(sportLabel(sport, sub_type, { language, mode: 'withParent' }))
  }
  return [...new Set(names)].join(', ')
}
