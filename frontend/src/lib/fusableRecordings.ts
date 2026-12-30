/**
 * The recordings of a group that can be fused, or none when fewer than two are
 * left. A recording that went into a fusion cannot be fused again; the result
 * of a fusion can. An API process of the previous version, during an update,
 * sends no count; the server checks the sources in any case.
 */
export function fusableRecordings<T extends { fusion_source_count?: number }>(recordings: T[]): T[] {
  const available = recordings.filter(recording => !recording.fusion_source_count)
  return available.length >= 2 ? available : []
}
