import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import { BIDIRECTIONAL_DEFAULT, deriveTrailDifficultyColor } from './constants'
import type { SegmentMetadata } from './SegmentSidebar'

function initialSegmentMetadata(mode: SegmentEditorModalProps['mode'], sourceActivityId?: string): SegmentMetadata {
  const segType = mode === 'lap' ? 'lap' : 'standard'
  const isPublic = !(mode === 'checkpoint' && sourceActivityId)
  return {
    name: '',
    segType,
    sportTypes: null,
    sacScale: null,
    mtbScale: null,
    surface: null,
    difficultyColor: null,
    bidirectional: BIDIRECTIONAL_DEFAULT[segType],
    userEditedBidirectional: false,
    isPublic,
    visibility: isPublic ? 'public' : 'private',
    accessScopeId: null,
  }
}

export function useSegmentMetadata(mode: SegmentEditorModalProps['mode'], sourceActivityId?: string) {
  const { i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)

  // ── All sport types for the sidebar selector ──────────────────────────────
  const allSportTypes = useMemo(
    () =>
      SPORT_DEFS.map(s => ({
        key: s.sportType,
        label: sportLabel(s.sportType, undefined, { language }),
        category: s.categoryKey,
      })),
    [language],
  )

  // ── Metadata state ────────────────────────────────────────────────────────
  const [meta, setMeta] = useState(() => initialSegmentMetadata(mode, sourceActivityId))

  const patchMeta = useCallback((patch: Partial<SegmentMetadata>) => {
    setMeta(prev => {
      const next = { ...prev, ...patch }
      if (next.segType === 'trail') {
        next.difficultyColor = deriveTrailDifficultyColor(next.sacScale, next.mtbScale)
      }
      return next
    })
  }, [])

  // ── Initial-meta snapshot (for dirty-tracking of all meta fields) ─────────
  // Captured once when the component mounts (meta starts as all-empty defaults).
  // Any subsequent user change produces JSON inequality → isDirty fires.
  const initialMetaRef = useRef<SegmentMetadata | null>(null)
  useEffect(() => {
    if (initialMetaRef.current === null) {
      initialMetaRef.current = meta
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const resetMetadata = useCallback(
    () => setMeta(initialSegmentMetadata(mode, sourceActivityId)),
    [mode, sourceActivityId],
  )
  const initialMeta = initialMetaRef.current
  const metadataDirty =
    initialMeta !== null ? JSON.stringify(meta) !== JSON.stringify(initialMeta) : meta.name.length > 0

  return { meta, patchMeta, resetMetadata, allSportTypes, metadataDirty }
}
