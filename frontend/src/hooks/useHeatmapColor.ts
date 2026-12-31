import { useCallback, useState } from 'react'
import { loadHeatmapColor, saveHeatmapColor } from '@/lib/mapHeatmap'

/** The heatmap color that all maps share, and a setter that also stores it. */
export function useHeatmapColor(): [color: string, change: (hex: string) => void] {
  const [color, setColor] = useState(loadHeatmapColor)
  const change = useCallback((hex: string) => {
    setColor(hex)
    saveHeatmapColor(hex)
  }, [])
  return [color, change]
}
