import { SaxesParser, type SaxesTagNS } from 'saxes'
import { checkLimit, Course, InvalidGpx, numeric, position } from './lines'
import { fileProblem, type GpxPreview, type GpxResult } from './preview'

const children: Record<string, readonly string[]> = {
  gpx: ['metadata', 'name', 'trk', 'rte', 'wpt'],
  metadata: ['name'],
  trk: ['name', 'type', 'trkseg'],
  rte: ['name', 'type', 'rtept'],
  trkseg: ['trkpt'],
  trkpt: ['ele'],
  rtept: ['ele'],
  wpt: ['name', 'ele'],
}

function rootNamespace({ local, uri, attributes }: SaxesTagNS) {
  const version = attributes.version?.value
  if (
    local !== 'gpx' ||
    (version !== '1.0' && version !== '1.1') ||
    (uri && uri !== 'http://www.topografix.com/GPX/' + version.replace('.', '/'))
  )
    throw new InvalidGpx('format')
  return uri
}

function label(value: string) {
  const text = value.trim()
  const chars: string[] = []
  for (const c of text) {
    if (chars.length === 200) return chars.slice(0, 199).join('') + '…'
    chars.push(c)
  }
  return text
}

interface Sample {
  place: ReturnType<typeof position>
  name: string
  elevation: number | null
  invalid: boolean
}

function parserFor(preview: GpxPreview) {
  const parser = new SaxesParser({ xmlns: true })
  const stack: string[] = []
  let namespace = ''
  let text = ''
  let points = 0,
    waypoints = 0,
    parts = 0,
    source = 0,
    distance = 0
  let course: Course | undefined
  let sample: Sample | undefined

  parser.on('doctype', () => {
    throw new InvalidGpx('doctype')
  })
  parser.on('xmldecl', ({ encoding }) => {
    if (encoding && !/^utf-8$/i.test(encoding)) throw new InvalidGpx('encoding')
  })
  parser.on('error', () => {
    throw new InvalidGpx('xml')
  })
  parser.on('opentag', tag => {
    checkLimit('depth', stack.length + 1)
    const parent = stack.at(-1)
    if (parent === undefined) namespace = rootNamespace(tag)
    const known = parent === undefined || (tag.uri === namespace && children[parent]?.includes(tag.local))
    // Retain a sentinel for the entire unknown subtree, including extensions.
    const element = known ? tag.local : ''
    stack.push(element)
    switch (element) {
      case 'trk':
      case 'rte':
        checkLimit('parts', ++parts)
        course = new Course(element, ++source, preview)
        break
      case 'trkseg':
        checkLimit('parts', ++parts)
        course!.startSegment()
        break
      case 'wpt':
      case 'trkpt':
      case 'rtept':
        checkLimit('points', ++points)
        if (element === 'wpt') checkLimit('waypoints', ++waypoints)
        sample = {
          place: position(tag.attributes.lon?.value, tag.attributes.lat?.value),
          name: '',
          elevation: null,
          invalid: false,
        }
        break
      case 'name':
      case 'type':
      case 'ele':
        text = ''
        break
    }
  })
  const collect = (chunk: string) => {
    const element = stack.at(-1)
    if (element === 'name' || element === 'type' || element === 'ele') text += chunk
  }
  parser.on('text', collect)
  parser.on('cdata', collect)
  parser.on('closetag', () => {
    switch (stack.pop()) {
      case 'name':
        if (sample) sample.name = label(text)
        else if (course) course.name = label(text)
        else preview.metadataName = label(text)
        break
      case 'type':
        course!.type = label(text)
        break
      case 'ele': {
        const elevation = numeric(text)
        sample!.invalid ||= elevation === null
        sample!.elevation ??= elevation
        break
      }
      case 'wpt':
        if (typeof sample!.place === 'string')
          preview.notices.push({ reason: sample!.place, kind: 'wpt', source: waypoints, count: 1 })
        else preview.waypoints.push({ coordinates: sample!.place, name: sample!.name })
        if (sample!.invalid) preview.notices.push({ reason: 'elevation', kind: 'wpt', source: waypoints, count: 1 })
        sample = undefined
        break
      case 'trkpt':
      case 'rtept':
        course!.add(sample!.place, sample!.elevation, sample!.invalid)
        sample = undefined
        break
      case 'trkseg':
        course!.endSegment()
        break
      case 'trk':
      case 'rte':
        distance += course!.finish()
        checkLimit('distanceM', distance)
        course = undefined
        break
    }
  })
  return parser
}

/** Decode incrementally inside the worker. Never expose parser messages or input text on failure. */
export async function parseGpx(file: File): Promise<GpxResult> {
  const error = fileProblem(file)
  if (error) return { error }
  const preview: GpxPreview = { metadataName: '', lines: [], waypoints: [], notices: [] }
  const parser = parserFor(preview)
  const decoder = new TextDecoder('utf-8', { fatal: true })
  const chunkSize = 64 * 1024
  try {
    for (let offset = 0; offset < file.size; offset += chunkSize) {
      const bytes = await file.slice(offset, offset + chunkSize).arrayBuffer()
      let chunk: string
      try {
        chunk = decoder.decode(bytes, { stream: offset + chunkSize < file.size })
      } catch {
        return { error: 'encoding' }
      }
      parser.write(chunk)
    }
    parser.close()
    if (!preview.lines.length && !preview.waypoints.length) return { error: 'empty', notices: preview.notices }
    return { preview }
  } catch (e) {
    return { error: e instanceof InvalidGpx ? e.reason : 'read' }
  }
}
