import type { WorkshopQuery, WorkshopRow, WorkshopView } from '@/api/workshop'
import { definitionOf } from './editor/catalog'
import { inventoryQuery } from './InventoryAt'
import type { WorkshopSelection } from './selection'
import { useRecords } from './useRecords'

export interface AssemblySource {
  /** Complete equipment rows or today's complete inventory. Undefined while loading. */
  parts?: readonly WorkshopRow[]
  retryParts?: () => void
  /** All mounted parts at the account page's instant, before local filters. */
  mountedSnapshot?: 'pending' | Pick<WorkshopView, 'items' | 'asOf' | 'revision'>
}

interface AssemblyRequest extends AssemblySource {
  detail?: WorkshopView
  gear?: string
  selection: WorkshopSelection
  day?: string
}

function listedSource(
  { detail, gear, selection, day, parts, retryParts, mountedSnapshot }: AssemblyRequest,
  holder?: string,
) {
  if (day) return
  if (gear) {
    // A period can end before the current mounting. Only a snapshot covers every child.
    if (gear !== holder || (selection.range.from && !selection.historical)) return
  } else if (selection.historical) {
    if (!holder || !mountedSnapshot) return
    if (mountedSnapshot === 'pending') return { parts: undefined }
    if (mountedSnapshot.asOf !== detail?.asOf || mountedSnapshot.revision !== detail.revision) return
    return { parts: mountedSnapshot.items }
  }
  return { parts, retryParts }
}

// Every descendant inherits the equipment of its parent. In storage even an
// untemplated part can hold children, and the equipment list cannot see them.
function assemblyQuery(holder?: string, asOf?: string): WorkshopQuery {
  if (holder) return { view: 'equipment', gear: holder, mount: asOf ? 'asOf' : 'current', asOf }
  return asOf ? { view: 'inventory', mount: 'all', kind: 'part', asOf } : inventoryQuery
}

export function useAssemblyParts(request: AssemblyRequest) {
  const { selection, detail } = request
  const row = detail?.part
  const locationOf = (item: WorkshopRow) => (selection.historical ? item.at : item.today)
  const location = row && locationOf(row)
  const holder = location?.gearId
  const listed = listedSource(request, holder)
  const asOf = selection.historical ? (selection.range.asOf ?? detail?.asOf) : undefined
  // A fill cannot be a parent, but a fill in an assembly still needs its siblings for the setup.
  const needsParts = !!row && location?.state !== 'consumed' && (!row.fill || !!location?.parentId)
  const records = useRecords(
    assemblyQuery(holder, asOf),
    needsParts && !listed && selection.rangeValid && selection.asOfValid,
    true,
  )
  const onRetry = listed ? listed.retryParts : records.failed ? records.retry : undefined
  const parts = listed ? listed.parts : records.pending ? undefined : records.view?.items
  const rows = needsParts && !onRetry ? parts : undefined
  const children = (id?: string) =>
    id ? (rows ?? []).filter(item => item.target.kind === 'part' && locationOf(item).parentId === id) : []
  const mounted = children(row?.target.id)
  const parentId = location?.parentId
  return {
    location,
    mounted,
    isAssembly: !!row?.bikeSlots?.length || !!(row && definitionOf(row)?.template?.slots?.length) || mounted.length > 0,
    pending: needsParts && !rows && !onRetry,
    onRetry: needsParts ? onRetry : undefined,
    parentName: parentId && rows?.find(item => item.target.id === parentId)?.name,
    siblings: children(parentId),
  }
}
