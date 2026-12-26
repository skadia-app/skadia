import ColorPicker from '@/components/ColorPicker'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import type { SportColors } from '@/lib/sportColors'

export function useSportColorEditor(preview: SportColors | null, onPreview: (colors: SportColors | null) => void) {
  const settings = useGlobalSportSettings()

  function displayColor(sport: string) {
    return preview?.[sport] ?? settings.getSportColor(sport)
  }

  function colorPicker(sports: string[], mixedColor?: string) {
    if (!sports.length) return null
    const first = displayColor(sports[0])
    const value = mixedColor && sports.some(sport => displayColor(sport) !== first) ? mixedColor : first

    // Changing the target set unmounts the old picker and discards its draft.
    return (
      <ColorPicker
        key={sports.join(',')}
        value={value}
        onChange={hex => onPreview(Object.fromEntries(sports.map(sport => [sport, hex])))}
        onCancel={() => onPreview(null)}
        onConfirm={hex => {
          onPreview(null)
          settings.setSportColors(sports, hex)
        }}
      />
    )
  }

  return { ...settings, colorPicker }
}
