import { readFileSync } from 'node:fs'
import path from 'node:path'

/** A source of notices with what was checked about its license. */
export interface CheckedSource {
  type: 'closures' | 'avalanche' | 'weather'
  credit?: string
  documents?: { url: string; sha256: string }[]
  key: string
  name: string
  api: string
  terms?: { page: string; texts: string[] }[]
  /** The source whose terms name this one as well. */
  same_terms_as?: string
  licenses: { name: string; uri: string }[]
  /** The address of the reports in each language. */
  files?: Partial<Record<string, string>>
  publishers: {
    id: string
    name: string
    licenses: string[]
    datasets?: { title: string; url: string; terms?: string }[]
  }[]
}

/** The outlines of the regions, whose license is a file of its own. */
interface CheckedRegions {
  url: string
  license_file: string
  license_sha256: string
}

// Read and not imported: the images build the frontend without the server beside it.
const CHECKED = path.resolve(import.meta.dirname, '../../services/api/internal/geonotice/sources.json')
const checked: { sources: CheckedSource[]; regions: CheckedRegions } = JSON.parse(readFileSync(CHECKED, 'utf8'))

export const SOURCES = checked.sources
export const REGIONS = checked.regions
