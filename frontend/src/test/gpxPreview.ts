import { File as LocalFile } from 'node:buffer'
import { vi } from 'vitest'
import { parseGpx } from '@/lib/gpx/parse'
import type { GpxResult } from '@/lib/gpx/preview'

/** Run the real reader in-process, with the same message boundary as the browser. */
export function localGpxReader() {
  const started = vi.fn()
  vi.stubGlobal(
    'Worker',
    class {
      onmessage!: (event: { data: GpxResult }) => void
      terminate() {}
      async postMessage(file: File) {
        started(file)
        this.onmessage({ data: await parseGpx(file) })
      }
    },
  )
  return started
}

export function previewFile(body: string) {
  return new LocalFile(['<gpx version="1.1">', body, '</gpx>'], 'example-preview.Gpx') as unknown as File
}

export const mixed = previewFile(`
  <trk><name>Test ridge</name>
    <trkseg><trkpt lat="0" lon="179"/><trkpt lat="1" lon="-179"/></trkseg>
    <trkseg><trkpt lat="1" lon="-179"/><trkpt lat="2" lon="-178"/></trkseg>
    <trkseg><trkpt lat="1" lon="179"/><trkpt lat="0" lon="-179"/></trkseg>
    <trkseg><trkpt lat="90" lon="0"/></trkseg>
  </trk>
  <rte><name>Return</name><rtept lat="2" lon="-178"/><rtept lat="0" lon="179"/></rte>
  <wpt lat="4" lon="-175"><name>&lt;Stop&gt;</name></wpt>`)
