import { useState } from 'react'

const MAX_SOURCES = 6

/**
 * The sources of a fusion and the choices that name one of them. A change by
 * hand starts the choices over. A recording that drops out of the pool, for
 * example after a merge in another window, leaves the selection with the choices
 * that name it; `refill` chooses again for its data fields among the sources that
 * stay, everything else stays as it is.
 */
export function useFusionSelection(
  poolIds: string[],
  refill: (fields: string[], sources: string[]) => Record<string, string>,
) {
  const [selectedSources, setSelectedSources] = useState(() => poolIds.slice(0, MAX_SOURCES))
  const [fieldMap, setFieldMap] = useState<Record<string, string>>({})
  // Either a source ID (= tags from that source only) or "fuse" (= all tags).
  const [tagsSelection, setTagsSelection] = useState<string | null>(null)
  const [titleSource, setTitleSource] = useState<string | null>(null)
  const [gpsPrimarySource, setGpsPrimarySource] = useState('')
  // Remember only previously chosen fields so delayed streams can replace them
  // without preselecting unrelated fields or overwriting later choices.
  const [lostFields, setLostFields] = useState<string[]>([])

  if (selectedSources.some(id => !poolIds.includes(id))) {
    const gone = (id: string | null) => !!id && id !== 'fuse' && !poolIds.includes(id)
    const remaining = selectedSources.filter(id => !gone(id))
    const entries = Object.entries(fieldMap)
    const dropped = entries.filter(([, id]) => gone(id)).map(([field]) => field)
    setSelectedSources(remaining)
    setFieldMap({ ...Object.fromEntries(entries.filter(([, id]) => !gone(id))), ...refill(dropped, remaining) })
    if (dropped.length) setLostFields([...new Set([...lostFields, ...dropped])])
    if (gone(titleSource)) setTitleSource(null)
    if (gone(tagsSelection)) setTagsSelection(null)
    if (gone(gpsPrimarySource)) setGpsPrimarySource('')
  }

  const replaceByHand = (sources: string[]) => {
    setSelectedSources(sources)
    setLostFields([])
    setGpsPrimarySource('')
    setFieldMap({})
    setTitleSource(null)
    setTagsSelection(null)
  }
  const unselected = poolIds.find(id => !selectedSources.includes(id))

  return {
    selectedSources,
    fieldMap,
    setFieldMap,
    tagsSelection,
    setTagsSelection,
    titleSource,
    setTitleSource,
    gpsPrimarySource,
    setGpsPrimarySource,
    lostFields,
    changeSource: (index: number, value: string) =>
      replaceByHand(selectedSources.map((id, i) => (i === index ? value : id))),
    removeSource: (index: number) => replaceByHand(selectedSources.filter((_, i) => i !== index)),
    canAddSource: selectedSources.length < MAX_SOURCES && !!unselected,
    addSource: () => {
      if (!unselected) return
      setSelectedSources([...selectedSources, unselected])
    },
  }
}
