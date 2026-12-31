import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGear } from '@/api/gear'
import { fetchTags } from '@/api/tags'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { AnalyticsFilterState } from '@/lib/analyticsFilters'
import { displayTagName } from '@/lib/i18nDisplay'
import { countryNameFormatter, placeSearchLocale } from '@/lib/placeSearchArea'
import { generateActivityFilterOptions, getOptionKey } from '@/lib/sportOptions'
import { sportLabel } from '@/lib/sportTaxonomy'
import { SEASON_OPTIONS, WEEKDAY_OPTIONS } from './calendarOptions'

type Translate = ReturnType<typeof useTranslation>['t']

const labelled = (t: Translate, filter: string, value: string) => t('analyticsPage.summary.valueOf', { filter, value })

function sportName(key: string, language: ReturnType<typeof supportedLanguageFrom>): string {
  const option = generateActivityFilterOptions(language)
    .flatMap(group => group.children ?? [group])
    .find(candidate => getOptionKey(candidate) === key)
  const [sportType, subType] = key.split(':')
  return option?.label ?? sportLabel(sportType, subType, { language })
}

function flagChips(filters: AnalyticsFilterState, t: Translate): string[] {
  const marks = [
    [filters.isCommute, t('analyticsPage.filters.commute')],
    [filters.isRace, t('analyticsPage.filters.race')],
  ].flatMap(([value, label]) => {
    if (!value) return []
    return [value === 'true' ? label : labelled(t, label, t('analyticsPage.filters.triState.without'))]
  })
  const traits = (
    [
      [filters.isElectric, t('analyticsPage.filters.electricAssist')],
      [filters.isIndoor, t('analyticsPage.filters.indoor')],
      [filters.isVirtual, t('analyticsPage.filters.virtual')],
    ] as const
  ).flatMap(([value, label]) => {
    if (value === null) return []
    return [labelled(t, label, t(`analyticsPage.filters.triState.${value ? 'only' : 'without'}`))]
  })
  return [...marks, ...traits]
}

function rangeChips(filters: AnalyticsFilterState, t: Translate): string[] {
  return [
    [filters.distMin, filters.distMax, t('analyticsPage.filters.distanceKm')],
    [filters.elevMin, filters.elevMax, t('analyticsPage.filters.elevationM')],
    [filters.hrMin, filters.hrMax, t('analyticsPage.filters.heartRateBpm')],
    [filters.powerMin, filters.powerMax, t('analyticsPage.filters.powerW')],
    [filters.paceMin, filters.paceMax, t('analyticsPage.summary.pace')],
  ].flatMap(([min, max, label]) => {
    if (min && max) return [labelled(t, label, `${min}–${max}`)]
    if (min) return [labelled(t, label, `≥ ${min}`)]
    return max ? [labelled(t, label, `≤ ${max}`)] : []
  })
}

/** One chip per list: countries, seasons and weekdays. */
function placeAndCalendarChips(filters: AnalyticsFilterState, t: Translate, locale: string): string[] {
  const countryName = countryNameFormatter(placeSearchLocale(locale))
  const lists = [
    filters.countries.map(code => countryName(code, code)),
    filters.seasons.map(season => {
      const option = SEASON_OPTIONS.find(candidate => candidate.value === season)
      return option ? t(`analyticsPage.filters.seasons.${option.labelKey}`) : season
    }),
    filters.weekdays.map(day => {
      const option = WEEKDAY_OPTIONS.find(candidate => candidate.value === day)
      return option ? t(`analyticsPage.filters.weekdays.${option.labelKey}`) : String(day)
    }),
  ]
  return lists.filter(names => names.length > 0).map(names => names.join(', '))
}

/** No control sets these; links from earlier versions do, and the statistics apply them. */
function oldLinkChips(filters: AnalyticsFilterState, t: Translate): string[] {
  return (
    [
      ['timeOfDay', filters.timeOfDay],
      ['intensity', filters.intensity],
    ] as const
  ).flatMap(([filter, values]) => {
    if (values.length === 0) return []
    const names = values.map(value => t(`ruleEditor.optionLabels.${filter}.${value}`, { defaultValue: value }))
    return [labelled(t, t(`analyticsPage.summary.${filter}`), names.join(', '))]
  })
}

/** The names of the chosen tags and gear, from their own lists. */
function useFilterNames(filters: AnalyticsFilterState) {
  const { t } = useTranslation()
  const { data: tags } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
    enabled: filters.includeTags.length > 0 || filters.excludeTags.length > 0,
  })
  const { data: gear } = useQuery({
    queryKey: ['gear'],
    queryFn: () => fetchGear(),
    enabled: Boolean(filters.gearId) || filters.includeGear.length > 0 || filters.excludeGear.length > 0,
  })

  // While the list loads, the name is not yet known to be missing.
  const tagName = (id: string) => {
    const tag = tags?.find(candidate => candidate.id === id)
    if (tag) return displayTagName(tag, t)
    return tags ? t('analyticsPage.summary.unknownTag') : '…'
  }
  const gearName = (id: string) => {
    const item = gear?.find(candidate => candidate.id === id)
    if (item) return item.name
    return gear ? t('analyticsPage.summary.unknownGear') : '…'
  }
  return { tagName, gearName }
}

/**
 * The text of each active filter. Every filter that `activeFilterCount` counts
 * has to appear here, or the page filters without saying so.
 */
export function useFilterSummary(filters: AnalyticsFilterState): string[] {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { tagName, gearName } = useFilterNames(filters)
  const without = (name: string) => t('analyticsPage.summary.without', { name })

  const period = [filters.from, filters.to].filter(Boolean).join(' – ')
  const sports =
    filters.sportTypes.length > 1
      ? [t('analyticsPage.summary.sportTypes', { count: filters.sportTypes.length })]
      : filters.sportTypes.map(key => sportName(key, language))

  return [
    ...(period ? [period] : []),
    ...sports,
    ...flagChips(filters, t),
    ...rangeChips(filters, t),
    ...placeAndCalendarChips(filters, t, i18n.language),
    ...oldLinkChips(filters, t),
    ...(filters.tags.length > 0 ? [filters.tags.join(', ')] : []),
    ...filters.includeTags.map(tagName),
    ...filters.excludeTags.map(id => without(tagName(id))),
    ...(filters.gearId ? [gearName(filters.gearId)] : []),
    ...filters.includeGear.map(gearName),
    ...filters.excludeGear.map(id => without(gearName(id))),
  ]
}
