import { describe, expect, it } from 'vitest'

import type { FusionCandidate } from '../importWizard'
import type { RecordingPreview } from '../recordingGroups'
import { modifierJSONKey, modifierKeysForCapability } from '@/lib/sportModifiers'

const modifierKeys = ['is_electric', 'is_indoor', 'is_virtual'] satisfies Array<
  keyof FusionCandidate & keyof RecordingPreview
>

describe('import wizard modifier wire shape', () => {
  it('keeps fusion activity-state modifier fields aligned with generated metadata', () => {
    const expected = modifierKeysForCapability('activity_state').filter(key => key !== 'is_commute')
    expect(modifierKeys).toEqual(expected)
    const candidatePayload = Object.fromEntries(modifierKeys.map(key => [modifierJSONKey(key), true]))
    for (const key of expected) expect(candidatePayload).toHaveProperty(modifierJSONKey(key))
  })
})
