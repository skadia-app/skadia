import { useEffect, useRef, useState } from 'react'
import { AlertTriangle, Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { RouteSuggestion } from '@/api/routes'
import type { VariantDescriptor } from '@/api/routes'
import { PathBanResult } from './PathBanResult'
import { suggestedLengthM } from '@/hooks/routePlanner/suggestion'
import { INTERACTIVE_DESCRIPTOR_KEYS } from '@/lib/descriptorFilter'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { descriptorLabel, loopQualityDisplay, suggestRoutesStrings, variantLabel } from '@/lib/strings/suggest-routes'

export const SUGGESTION_COLORS = ['#F97316', '#3B82F6', '#22C55E', '#A855F7', '#EF4444']
// Orange, Blue, Green, Purple, Red — 5 distinct colors for up to 5 variants

interface RouteComparisonPanelProps {
  suggestions: RouteSuggestion[]
  partialSearch?: boolean
  hoveredIndex: number | null
  onHover: (index: number | null) => void
  onSelect: (index: number) => void
  onCancel: () => void
  onHoverDescriptor?: (key: string | null) => void
  onClickDescriptor?: (key: string) => void
}

/** As large as the map, so the list scrolls and its rows wrap when the map is small. */
export default function RouteComparisonPanel(props: RouteComparisonPanelProps) {
  return (
    <div className="@container absolute inset-x-2 top-2 bottom-[var(--map-controls-bottom,1rem)] z-50 flex items-end justify-center pointer-events-none">
      <SuggestionList {...props} />
    </div>
  )
}

function SuggestionList({
  suggestions,
  partialSearch,
  hoveredIndex,
  onHover,
  onSelect,
  onCancel,
  onHoverDescriptor,
  onClickDescriptor,
}: RouteComparisonPanelProps) {
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()

  const [expandedRoutes, setExpandedRoutes] = useState<Set<number>>(new Set())
  function toggleExpand(routeIdx: number) {
    setExpandedRoutes(prev => {
      const next = new Set(prev)
      if (next.has(routeIdx)) next.delete(routeIdx)
      else next.add(routeIdx)
      return next
    })
  }

  // Reset expanded state when suggestions list changes (stale indices after re-suggest)
  useEffect(() => {
    setExpandedRoutes(new Set())
  }, [suggestions])

  // Outside-click collapse (Spec §6.2)
  const panelRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (expandedRoutes.size === 0) return
    function onDocDown(e: MouseEvent) {
      if (panelRef.current && !panelRef.current.contains(e.target as Node)) {
        setExpandedRoutes(new Set())
      }
    }
    document.addEventListener('mousedown', onDocDown)
    return () => document.removeEventListener('mousedown', onDocDown)
  }, [expandedRoutes.size])

  // One loop within the range is enough: the list shows the values of the others.
  const { ascentNotAchieved, distanceNotAchieved, partialSearch: searchLimited } = suggestRoutesStrings.warnings
  const missedTargets = [
    !suggestions.some(s => s.ascent_target_achieved) && ascentNotAchieved,
    !suggestions.some(s => s.distance_target_achieved) && distanceNotAchieved,
  ].filter(note => note !== false)
  const notes = partialSearch ? [...missedTargets, searchLimited] : missedTargets

  return (
    <div
      ref={panelRef}
      className="flex max-h-full min-w-0 max-w-xl flex-col gap-2 pointer-events-auto rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-3"
    >
      <div className="flex items-center justify-between px-1">
        <span className="text-xs font-semibold text-neutral-900 dark:text-neutral-100">
          {t('routePlanner.comparison.title', { count: suggestions.length })}
        </span>
      </div>

      <div className="min-h-0 space-y-1 overflow-y-auto">
        {notes.length > 0 && <Notes notes={notes} isWarning={missedTargets.length > 0} />}
        {suggestions.map((s, i) => {
          const isHovered = hoveredIndex === i
          const distance = formatDistanceCompact(suggestedLengthM(s))
          const ariaLabel = t('routePlanner.comparison.routeAria', {
            number: i + 1,
            distance,
            ascent: formatElevation(s.ascent_m),
          })
          return (
            <div
              key={i}
              role="button"
              tabIndex={0}
              aria-label={ariaLabel}
              className={`flex flex-col gap-1 px-2.5 py-2 rounded-lg transition-colors cursor-pointer ${
                isHovered ? 'bg-neutral-100 dark:bg-neutral-800' : 'hover:bg-neutral-50 dark:hover:bg-neutral-800/50'
              }`}
              onMouseEnter={() => onHover(i)}
              onMouseLeave={() => onHover(null)}
              onFocus={() => onHover(i)}
              onBlur={() => onHover(null)}
              onClick={() => onSelect(i)}
              onKeyDown={e => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault()
                  onSelect(i)
                }
              }}
            >
              {s.ignored_path_bans_m !== undefined && <PathBanResult metres={s.ignored_path_bans_m} />}
              {/* Row 1: Numeric line — Color dot + Label + Distance + Ascent + Descent + Loop badge + Button */}
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 @lg:flex-nowrap @lg:gap-x-3">
                {/* Color dot */}
                <span
                  className="w-3 h-3 rounded-full shrink-0"
                  style={{ backgroundColor: SUGGESTION_COLORS[i % SUGGESTION_COLORS.length] }}
                />

                {/* Variant label (no chips here) */}
                <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400 w-20 shrink-0 truncate">
                  {variantLabel(s.variant_id || '', t)}
                </span>

                {/* Distance */}
                <span className="text-xs font-semibold text-neutral-900 dark:text-neutral-100 @lg:w-16 text-right tabular-nums whitespace-nowrap">
                  {distance}
                </span>

                {/* Ascent */}
                <span className="text-xs text-neutral-600 dark:text-neutral-300 @lg:w-16 text-right tabular-nums whitespace-nowrap">
                  <span className="text-green-600 dark:text-green-400">&#8593;</span> {formatElevation(s.ascent_m)}
                </span>

                {/* Descent */}
                <span className="text-xs text-neutral-600 dark:text-neutral-300 @lg:w-16 text-right tabular-nums whitespace-nowrap">
                  <span className="text-red-500 dark:text-red-400">&#8595;</span> {formatElevation(s.descent_m)}
                </span>

                {/* Loop quality badge */}
                {s.loop_quality &&
                  (() => {
                    const quality = loopQualityDisplay(s.loop_quality, t)
                    return (
                      <span
                        className="text-[10px] px-1.5 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300"
                        title={quality.label}
                      >
                        {quality.icon}
                      </span>
                    )
                  })()}

                {/* Select button */}
                <button
                  onClick={e => {
                    e.stopPropagation()
                    onSelect(i)
                  }}
                  className="ml-auto px-2.5 py-1 text-[11px] font-medium rounded-md bg-accent-DEFAULT text-white hover:bg-accent-600 transition-colors cursor-pointer shrink-0"
                >
                  {t('routePlanner.comparison.apply')}
                </button>
              </div>

              {/* Row 2: Descriptor chips — only rendered when descriptors are present */}
              {s.variant_descriptors &&
                s.variant_descriptors.length > 0 &&
                (() => {
                  const sorted = [...s.variant_descriptors].sort((a, b) => b.magnitude - a.magnitude)
                  const isExpanded = expandedRoutes.has(i)
                  const visible = isExpanded ? sorted : sorted.slice(0, 3)
                  const remaining = sorted.length - 3
                  return (
                    <div className="flex flex-wrap gap-0.5 pl-6">
                      {/* pl-6 (24px) aligns under the variant label, past the color dot (w-3) + gap-3 (12px) */}
                      {visible.map((d: VariantDescriptor, idx: number) => {
                        const label = descriptorLabel(d.key, d.display_value, t)
                        const interactive = INTERACTIVE_DESCRIPTOR_KEYS.has(d.key)
                        if (interactive) {
                          return (
                            <button
                              key={idx}
                              type="button"
                              className="descriptor-chip text-[9px] leading-tight px-1 py-px rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 whitespace-nowrap hover:bg-neutral-200 dark:hover:bg-neutral-700"
                              title={label}
                              onMouseEnter={() => onHoverDescriptor?.(d.key)}
                              onMouseLeave={e => {
                                // Race-fix: if pointer moves directly to another descriptor chip,
                                // that chip's onMouseEnter has not yet fired; naive null-clear here
                                // would overwrite the incoming chip's hover. Skip clear if
                                // relatedTarget is any other .descriptor-chip in this panel.
                                const rt = e.relatedTarget as HTMLElement | null
                                if (rt && rt.closest?.('.descriptor-chip')) return
                                onHoverDescriptor?.(null)
                              }}
                              onClick={e => {
                                e.stopPropagation()
                                onClickDescriptor?.(d.key)
                              }}
                            >
                              {label}
                            </button>
                          )
                        }
                        return (
                          <span
                            key={idx}
                            className="text-[9px] leading-tight px-1 py-px rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 whitespace-nowrap"
                            title={label}
                          >
                            {label}
                          </span>
                        )
                      })}
                      {!isExpanded && remaining > 0 && (
                        <button
                          type="button"
                          className="text-[9px] leading-tight px-1 py-px rounded bg-neutral-200 dark:bg-neutral-700 text-neutral-600 dark:text-neutral-300"
                          onClick={e => {
                            e.stopPropagation()
                            toggleExpand(i)
                          }}
                        >
                          {t('routePlanner.comparison.moreDescriptors', { count: remaining })}
                        </button>
                      )}
                    </div>
                  )
                })()}
            </div>
          )
        })}
      </div>

      <div className="flex justify-end px-1">
        <button
          onClick={onCancel}
          className="px-3 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('routePlanner.comparison.cancel')}
        </button>
      </div>
    </div>
  )
}

type Note = { titleKey: string; messageKey: string }

// Part of the list, so it does not cover the buttons there.
function Notes({ notes, isWarning }: { notes: Note[]; isWarning: boolean }) {
  const { t } = useTranslation()
  const Icon = isWarning ? AlertTriangle : Info
  return (
    <div
      role={isWarning ? 'alert' : 'status'}
      className={`flex gap-2 rounded-lg border px-3 py-2 text-xs ${
        isWarning
          ? 'bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200'
          : 'bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300'
      }`}
    >
      <Icon className="h-4 w-4 shrink-0 mt-0.5" aria-hidden />
      <div className="space-y-1">
        {notes.map(note => (
          <div key={note.titleKey}>
            <p className="font-medium">{t(note.titleKey)}</p>
            <p>{t(note.messageKey)}</p>
          </div>
        ))}
      </div>
    </div>
  )
}
