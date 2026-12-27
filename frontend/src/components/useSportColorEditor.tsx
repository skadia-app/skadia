import type { SportTypeStatItem } from '@/api/stats'
import { useSportTypeStats } from '@/hooks/useSportTypeStats'
import ColorPicker from '@/components/ColorPicker'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import {
  applySportColorPatch,
  categoryColorKey,
  groupColorPatch,
  resolveCategoryColor,
  resolveSportColor,
  sportRefFromColorKey,
  type SportColorPatch,
} from '@/lib/sportColors'

const NO_TARGETS: SportTypeStatItem[] = []

/**
 * Swatches for single entries and for rows that stand for several. The preview
 * is the write that saving would make, so both show the same colors.
 */
export function useSportColorEditor(
  preview: SportColorPatch['colors'] | null,
  onPreview: (colors: SportColorPatch['colors'] | null) => void,
) {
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
  const palette = preview ? applySportColorPatch(settings.customColors, { colors: preview }) : settings.customColors

  function displayColor(key: string) {
    return resolveSportColor(palette, sportRefFromColorKey(key))
  }

  function picker(
    id: string,
    keys: string[],
    patchFor: (color: string) => SportColorPatch['colors'],
    category?: string,
  ) {
    const first = displayColor(keys[0])
    const mixed = keys.some(key => displayColor(key) !== first)
    const swatch = mixed ? '#888888' : first

    // Changing the target set unmounts the old picker and discards its draft.
    return (
      <ColorPicker
        key={id}
        value={category ? resolveCategoryColor(palette, category, swatch) : swatch}
        mixed={mixed}
        onChange={hex => onPreview(patchFor(hex))}
        onCancel={() => onPreview(null)}
        onConfirm={hex => {
          onPreview(null)
          settings.saveColors(patchFor(hex))
        }}
      />
    )
  }

  /** One sport or subtype. Colors chosen below it stay. */
  function colorPicker(key: string) {
    return picker(key, [key], color => ({ [key]: color }))
  }

  function groupColorPicker(keys: string[], category?: string, wholeSports?: string[]) {
    if (!keys.length) return null
    return picker(
      [category, ...keys, '', ...(wholeSports ?? [])].join(','),
      keys,
      color => groupColorPatch(keys, color, category, wholeSports),
      category && palette[categoryColorKey(category)] ? category : undefined,
    )
  }

  return { ...settings, colorPicker, groupColorPicker, stats, statsHint }
}
