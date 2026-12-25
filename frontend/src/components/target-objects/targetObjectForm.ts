import type {
  MultiPolygonGeometry,
  PointGeometry,
  PolygonGeometry,
  TargetGeometry,
  TargetPlace,
  TargetRegion,
} from '@/api/targetObjects'

/**
 * What the server lets the user do with a place or region. Administrators see
 * every object, but they change only their own ones and those they were given a
 * permission for.
 */
export function targetObjectRights(
  object: Pick<TargetPlace | TargetRegion, 'owner_user_id' | 'archived_at' | 'effective_permissions'>,
  me?: { user_id?: string } | null,
) {
  const isOwner = Boolean(me?.user_id && me.user_id === object.owner_user_id)
  const may = (permission: string) =>
    !object.archived_at && (isOwner || Boolean(object.effective_permissions?.includes(permission)))
  const fields = {
    metadata: may('edit_metadata'),
    geometry: may('edit_geometry'),
    visibility: may('publish'),
  }
  return {
    isOwner,
    fields,
    canEdit: fields.metadata || fields.geometry || fields.visibility,
    canArchive: may('hide_or_archive'),
  }
}

export function asPointGeometry(geometry: TargetGeometry): PointGeometry {
  if (geometry.type !== 'Point') throw new Error('invalidPointGeometry')
  return geometry
}

export function asRegionGeometry(geometry: TargetGeometry): PolygonGeometry | MultiPolygonGeometry {
  if (geometry.type === 'Point') throw new Error('invalidRegionGeometry')
  return geometry
}

export function targetObjectErrorMessage(error: unknown, t: (key: string) => string): string {
  if (!(error instanceof Error)) return t('targetObjects.tryAgain')
  if (error.message === 'invalidPointGeometry') return t('targetObjects.invalidPointGeometry')
  if (error.message === 'invalidRegionGeometry') return t('targetObjects.invalidRegionGeometry')
  return error.message
}
