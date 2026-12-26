import type { SportTypeStatItem } from '@/api/stats'
import { useSportTypeStats } from '@/hooks/useSportTypeStats'
import ColorPicker from '@/components/ColorPicker'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { categoryColorKey, colorsForSports, resolveCategoryColor, type SportColors } from '@/lib/sportColors'

const NO_TARGETS: SportTypeStatItem[] = []

export function useSportColorEditor(preview: SportColors | null, onPreview: (colors: SportColors | null) => void) {
  const settings = useGlobalSportSettings()
  const { data, isError } = useSportTypeStats(settings.hideUnused)
  // Only an explicit choice to show unused sports permits unfiltered writes.
  const statsHint =
    settings.hideUnused && (isError || !data)
      ? isError
        ? 'settingsPage.sports.statsFailed'
        : 'settingsPage.sports.loadingStats'
      : null
  const stats = settings.hideUnused ? (isError ? NO_TARGETS : (data ?? NO_TARGETS)) : null

  function displayColor(sport: string) {
    return preview?.[sport] ?? settings.getSportColor(sport)
  }

  function colorPicker(sports: string[], category?: string) {
    if (!sports.length) return null
    const first = displayColor(sports[0])
    const mixed = sports.some(sport => displayColor(sport) !== first)
    const swatch = mixed ? '#888888' : first
    const value = category
      ? (preview?.[categoryColorKey(category)] ?? resolveCategoryColor(settings.customColors, category, swatch))
      : swatch

    // Changing the target set unmounts the old picker and discards its draft.
    return (
      <ColorPicker
        key={`${category ?? ''}/${sports.join(',')}`}
        value={value}
        mixed={mixed}
        onChange={hex => onPreview(colorsForSports(category ? [...sports, categoryColorKey(category)] : sports, hex))}
        onCancel={() => onPreview(null)}
        onConfirm={hex => {
          onPreview(null)
          settings.setSportColors(sports, hex, category)
        }}
      />
    )
  }

  return { ...settings, colorPicker, stats, statsHint }
}
