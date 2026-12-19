import { useCallback, useEffect, useMemo, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { suggestSegmentEnrichment } from '@/api/segments'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { SegmentMetadata } from './SegmentSidebar'
import type { useSegmentTrackState } from './trackEditing'

interface EnrichmentOptions {
  mode: SegmentEditorModalProps['mode']
  track: Pick<ReturnType<typeof useSegmentTrackState>, 'editedTrackPoints' | 'range'>
  drawnCoords: [number, number][]
  segType: SegmentMetadata['segType']
  patchMeta: (patch: Partial<SegmentMetadata>) => void
}

export function useSegmentEnrichment({ mode, track, drawnCoords, segType, patchMeta }: EnrichmentOptions) {
  const { editedTrackPoints, range } = track
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const { data: caps } = useCapabilities()
  const segmentEnrichmentSuggestUnavailable = !!caps && !featureAvailable(caps, 'segment_enrichment_suggest')

  // ── Enrichment state ─────────────────────────────────────────────────────
  const [enrichmentSources, setEnrichmentSources] = useState<
    Partial<Record<'surface' | 'sac' | 'mtb', { coverage: number } | null>>
  >({})

  // Reset enrichment badges on range change
  useEffect(() => {
    setEnrichmentSources({})
  }, [range])
  // ── Enrichment mutation ───────────────────────────────────────────────────
  const enrichmentMutation = useMutation({
    mutationFn: suggestSegmentEnrichment,
    onSuccess: resp => {
      if (resp.reason === 'wintersport' || resp.reason === 'wassersport') return
      if (resp.reason === 'low_coverage') {
        addToast({ type: 'warning', title: t('segmentEditor.toasts.noOsmData') })
        return
      }
      const patch: Partial<SegmentMetadata> = {}
      const src: typeof enrichmentSources = {}
      if (resp.surface) {
        patch.surface = resp.surface.mixed ? 'Wechselnd' : (resp.surface.dominant ?? null)
        src.surface = { coverage: resp.coverage_pct }
      }
      if (resp.sac_scale) {
        patch.sacScale = resp.sac_scale.dominant ?? null
        src.sac = { coverage: resp.coverage_pct }
      }
      if (resp.mtb_scale) {
        patch.mtbScale = resp.mtb_scale.dominant ?? null
        src.mtb = { coverage: resp.coverage_pct }
      }
      patchMeta(patch)
      setEnrichmentSources(src)
    },
    onError: () => {
      addToast({ type: 'error', title: t('segmentEditor.toasts.osmFetchFailed'), message: t('common.retry') })
    },
  })

  const handleEnrichment = useCallback(() => {
    const coords: Array<[number, number]> =
      mode === 'track'
        ? editedTrackPoints.slice(range[0], range[1] + 1).map(p => [p.lng, p.lat])
        : mode === 'draw'
          ? drawnCoords
          : [] // lap-mode: enrichment disabled
    if (coords.length < 2) return
    enrichmentMutation.mutate({ coordinates: coords, seg_type: segType })
  }, [mode, editedTrackPoints, range, drawnCoords, segType, enrichmentMutation])

  const enrichmentDisabledReason = useMemo(() => {
    if (segmentEnrichmentSuggestUnavailable) return t('segmentEditor.enrichment.disabled.installation')
    if (segType === 'wintersport') return t('segmentEditor.enrichment.disabled.winter')
    if (mode === 'track' && range[0] === range[1]) return t('segmentEditor.enrichment.disabled.noSelection')
    if (mode === 'draw' && drawnCoords.length < 2) return t('segmentEditor.enrichment.disabled.tooFewPoints')
    if (mode === 'lap') return t('segmentEditor.enrichment.disabled.lap')
    if (mode === 'checkpoint') return t('segmentEditor.enrichment.disabled.checkpoint')
    return undefined
  }, [segmentEnrichmentSuggestUnavailable, segType, mode, range, drawnCoords.length, t])

  // ── Enrichment status text (screen-reader aria-live) ─────────────────────
  // Derived from enrichmentMutation state so SegmentSidebar's sr-only live
  // region announces both loading state AND the result (success / errors).
  const enrichmentStatus = useMemo(() => {
    if (enrichmentMutation.isPending) return t('segmentEditor.enrichment.status.loading')
    if (enrichmentMutation.isError) return t('segmentEditor.enrichment.status.error')
    const data = enrichmentMutation.data
    if (!data) return ''
    if (data.reason === 'low_coverage') return t('segmentEditor.enrichment.status.lowCoverage')
    if (data.reason === 'no_graph') return t('segmentEditor.enrichment.status.noGraph')
    if (data.reason === 'no_data') return t('segmentEditor.enrichment.status.noData')
    if (data.reason === 'wintersport') return '' // intentional no-op for winter
    const parts: string[] = []
    if (data.surface?.dominant) {
      const surfaceKey = `segmentsList.surfaces.${data.surface.dominant}`
      const surfaceValue = i18n.exists(surfaceKey) ? t(surfaceKey) : data.surface.dominant
      parts.push(t('segmentEditor.enrichment.status.surfacePart', { value: surfaceValue }))
    }
    if (data.sac_scale?.dominant) parts.push(`SAC ${data.sac_scale.dominant}`)
    if (data.mtb_scale?.dominant) parts.push(`MTB ${data.mtb_scale.dominant}`)
    const pct = Math.round((data.coverage_pct ?? 0) * 100)
    return parts.length > 0
      ? t('segmentEditor.enrichment.status.loadedWithDetails', { details: parts.join(', '), pct })
      : t('segmentEditor.enrichment.status.loaded', { pct })
  }, [enrichmentMutation.isPending, enrichmentMutation.isError, enrichmentMutation.data, t, i18n])

  const clearSource = useCallback((field: keyof typeof enrichmentSources) => {
    setEnrichmentSources(sources => ({ ...sources, [field]: null }))
  }, [])

  return {
    request: handleEnrichment,
    isPending: enrichmentMutation.isPending,
    sources: enrichmentSources,
    clearSource,
    disabledReason: enrichmentDisabledReason,
    status: enrichmentStatus,
  }
}
