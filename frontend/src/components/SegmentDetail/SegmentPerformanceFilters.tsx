import type { KeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { Segment } from '@/api/segments'
import { Pill } from '@/components/ui/Pill'
import type {
  PerformanceDirection,
  PerformanceDirectionOption,
  PerformanceSportOption,
} from '@/hooks/useSegmentPerformances'
import { FALLBACK_LANGUAGE, isSupportedLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { segmentDirectionLabel } from '@/lib/segmentDirection'
import { sportLabel } from '@/lib/sportTaxonomy'

interface SegmentPerformanceFiltersProps {
  segment?: Pick<Segment, 'segment_type' | 'climb_type'>
  sportOptions: PerformanceSportOption[]
  selectedSport: string | null
  onSelectSport: (sport: string) => void
  directionOptions: PerformanceDirectionOption[]
  selectedDirection: PerformanceDirection | null
  onSelectDirection: (direction: PerformanceDirection) => void
}

function handleRadioGroupKeyDown<T>(
  event: KeyboardEvent<HTMLDivElement>,
  values: readonly T[],
  current: T | null,
  onSelect: (value: T) => void,
) {
  if (values.length <= 1) return
  let delta = 0
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') delta = 1
  else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') delta = -1
  else return

  event.preventDefault()
  const idx = current === null ? 0 : values.indexOf(current)
  const nextIndex = ((idx < 0 ? 0 : idx) + delta + values.length) % values.length
  onSelect(values[nextIndex])
  const radios = event.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]')
  radios[nextIndex]?.focus()
}

export function SegmentPerformanceFilters({
  segment,
  sportOptions,
  selectedSport,
  onSelectSport,
  directionOptions,
  selectedDirection,
  onSelectDirection,
}: SegmentPerformanceFiltersProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE)

  const showSports = sportOptions.length > 1
  const showDirections = directionOptions.length > 1
  if (!showSports && !showDirections) return null

  return (
    <div className="flex flex-col sm:flex-row sm:flex-wrap sm:items-center gap-x-6 gap-y-2.5">
      {showSports && (
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
            {t('segmentDetail.performanceFilters.sport')}
          </span>
          <div
            role="radiogroup"
            aria-label={t('segmentDetail.performanceFilters.sport')}
            onKeyDown={event =>
              handleRadioGroupKeyDown(
                event,
                sportOptions.map(o => o.sport),
                selectedSport,
                onSelectSport,
              )
            }
            className="flex flex-wrap gap-1.5"
          >
            {sportOptions.map(option => {
              const active = option.sport === selectedSport
              return (
                <Pill
                  key={option.sport}
                  size="sm"
                  role="radio"
                  ariaChecked={active}
                  active={active}
                  tabIndex={active ? 0 : -1}
                  onClick={() => onSelectSport(option.sport)}
                  className="cursor-pointer max-sm:px-3 max-sm:py-1.5"
                >
                  {sportLabel(option.sport, undefined, { language })} ({option.filteredCount})
                </Pill>
              )
            })}
          </div>
        </div>
      )}

      {showDirections && (
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
            {t('segmentDetail.performanceFilters.direction')}
          </span>
          <div
            role="radiogroup"
            aria-label={t('segmentDetail.performanceFilters.direction')}
            onKeyDown={event =>
              handleRadioGroupKeyDown(
                event,
                directionOptions.map(o => o.direction),
                selectedDirection,
                onSelectDirection,
              )
            }
            className="flex flex-wrap gap-1.5"
          >
            {directionOptions.map(option => {
              const active = option.direction === selectedDirection
              const label = segmentDirectionLabel(segment, option.direction === 'reverse', t)
              return (
                <Pill
                  key={option.direction}
                  size="sm"
                  role="radio"
                  ariaChecked={active}
                  active={active}
                  tabIndex={active ? 0 : -1}
                  onClick={() => onSelectDirection(option.direction)}
                  className="cursor-pointer max-sm:px-3 max-sm:py-1.5"
                >
                  {label} ({option.filteredCount})
                </Pill>
              )
            })}
          </div>
        </div>
      )}
    </div>
  )
}
