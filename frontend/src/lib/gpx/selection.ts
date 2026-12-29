import type { GpxLine, GpxPreview } from './preview'

export interface GpxSelection {
  preview: GpxPreview
  visible: ReadonlySet<number>
  focused: number | null
  selected: ReadonlySet<number>
  showWaypoints: boolean
}

export function initialSelection(preview: GpxPreview): GpxSelection {
  const ids = preview.lines.map(line => line.id)
  return {
    preview,
    visible: new Set(ids),
    focused: ids[0] ?? null,
    selected: new Set(ids.length === 1 ? ids : []),
    showWaypoints: true,
  }
}

export type Choice =
  { kind: 'focus' | 'visibility' | 'select'; id: number } | { kind: 'all'; selected: boolean } | { kind: 'waypoints' }

function toggled(ids: ReadonlySet<number>, id: number) {
  const result = new Set(ids)
  if (result.has(id)) result.delete(id)
  else result.add(id)
  return result
}

export function changeChoice(state: GpxSelection, action: Choice): GpxSelection {
  const lines = state.preview.lines
  if ('id' in action && lines[action.id]?.id !== action.id) return state
  switch (action.kind) {
    case 'visibility':
      return { ...state, visible: toggled(state.visible, action.id) }
    case 'focus':
      return { ...state, focused: action.id }
    case 'waypoints':
      return { ...state, showWaypoints: !state.showWaypoints }
    case 'select':
      return { ...state, selected: toggled(state.selected, action.id) }
    case 'all':
      return { ...state, selected: new Set(action.selected ? lines.map(l => l.id) : []) }
  }
}

/** Preserve selection order for sequential import. Focus and visibility are independent. */
export function selectedLines(state: GpxSelection): GpxLine[] {
  return Array.from(state.selected, id => state.preview.lines[id]).filter(Boolean)
}

export function singleSelectedLine(state: GpxSelection): GpxLine | null {
  const lines = selectedLines(state)
  return lines.length === 1 ? lines[0] : null
}
