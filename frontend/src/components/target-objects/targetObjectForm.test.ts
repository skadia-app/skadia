import { describe, expect, it } from 'vitest'
import { targetObjectRights } from './targetObjectForm'

const none = { metadata: false, geometry: false, visibility: false }

describe('targetObjectRights', () => {
  it('gives the owner everything', () => {
    expect(targetObjectRights({ owner_user_id: 'owner' }, { user_id: 'owner' })).toEqual({
      isOwner: true,
      fields: { metadata: true, geometry: true, visibility: true },
      canEdit: true,
      canArchive: true,
    })
  })

  it('gives administrators and strangers nothing without a permission', () => {
    for (const me of [{ user_id: 'admin', is_admin: true }, { user_id: 'other' }, null, undefined]) {
      expect(targetObjectRights({ owner_user_id: 'owner' }, me)).toEqual({
        isOwner: false,
        fields: none,
        canEdit: false,
        canArchive: false,
      })
    }
  })

  it('does not take an object without a user for the own one', () => {
    expect(targetObjectRights({ owner_user_id: undefined }, {}).isOwner).toBe(false)
  })

  it('opens the fields each permission covers', () => {
    const rights = (...effective_permissions: string[]) =>
      targetObjectRights({ owner_user_id: 'owner', effective_permissions }, { user_id: 'other' })
    expect(rights('edit_metadata')).toMatchObject({ canEdit: true, fields: { ...none, metadata: true } })
    expect(rights('edit_geometry')).toMatchObject({ canEdit: true, fields: { ...none, geometry: true } })
    expect(rights('publish')).toMatchObject({ canEdit: true, fields: { ...none, visibility: true } })
    expect(rights('hide_or_archive')).toMatchObject({ canEdit: false, canArchive: true, fields: none })
  })

  it('leaves archived objects alone', () => {
    expect(
      targetObjectRights({ owner_user_id: 'owner', archived_at: '2026-01-01T00:00:00Z' }, { user_id: 'owner' }),
    ).toMatchObject({ canEdit: false, canArchive: false, fields: none })
  })
})
