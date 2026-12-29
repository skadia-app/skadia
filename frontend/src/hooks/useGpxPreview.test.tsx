import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { GpxFileBoundary } from '@/components/GpxFileBoundary'
import { resetAuthSession } from '@/lib/authSession'
import { refreshToken } from '@/lib/auth'
import { selectedLines, singleSelectedLine } from '@/lib/gpx/selection'
import type { GpxPreview, GpxResult } from '@/lib/gpx/preview'
import { useGpxPreview } from './useGpxPreview'
import { useWindowFileImport } from './useFileInput'

vi.mock('@/lib/auth', () => ({ refreshToken: vi.fn() }))
vi.mock('@/lib/queryClient', () => ({ clearQueryClientCache: vi.fn() }))
const workers: Reader[] = []
class Reader {
  constructor() {
    workers.push(this)
  }
  terminate = vi.fn()
  postMessage = vi.fn()
  onmessage!: (event: { data: GpxResult }) => void
  reply(data: GpxResult) {
    act(() => this.onmessage({ data }))
  }
}
const track = new File(['sample'], 'example.gpx')
const transfer = { files: [track], types: ['Files'] }
const upload = vi.fn(),
  openHub = vi.fn(),
  unavailable = vi.fn(),
  internal = vi.fn()
let allowed = true
let page: ReturnType<typeof useGpxPreview>

function Page() {
  page = useGpxPreview(() => allowed)
  return (
    <>
      <input {...page.input} aria-label="file" />
      <div data-testid="marker" onDrop={internal} />
    </>
  )
}
function Hub() {
  useWindowFileImport(openHub, upload)
  return <div data-file-import="" data-testid="hub" />
}
function mount(path = '/map', ready = true) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <GpxFileBoundary onUnavailable={unavailable}>
        <Hub />
        {ready ? <Page /> : <div data-testid="marker" />}
      </GpxFileBoundary>
    </MemoryRouter>,
  )
}

function preview(count = 1): GpxPreview {
  return {
    metadataName: 'Title',
    notices: [],
    waypoints: [{ coordinates: [0, 1], name: 'Point' }],
    lines: Array.from({ length: count }, (_, id) => ({
      id,
      kind: 'trk',
      source: id + 1,
      part: 1,
      parts: 1,
      name: String(id),
      type: '',
      coordinates: [
        [0, 0],
        [1, 0],
      ],
      distanceM: 111194.92664,
      profile: [
        { dist_m: 0, ele_m: null },
        { dist_m: 111194.92664, ele_m: -5 },
      ],
    })),
  }
}
const drop = () => fireEvent.drop(screen.getByTestId('marker'), { dataTransfer: transfer })
const pick = () => fireEvent.change(screen.getByLabelText('file'), { target: { files: [track] } })

beforeEach(() => {
  vi.clearAllMocks()
  vi.stubGlobal('Worker', Reader)
  allowed = true
  workers.length = 0
})
afterEach(() => vi.unstubAllGlobals())

it.each(['/map', '/routes', '/ROUTES/'])(
  'reserves external drops in %s before local handlers without swallowing internal gestures',
  path => {
    mount(path)
    const marker = screen.getByTestId('marker')
    fireEvent.dragOver(marker, { dataTransfer: transfer })
    expect(page.dragging).toBe(true)
    expect(drop()).toBe(false)
    expect(page.dragging).toBe(false)
    expect(workers[0].postMessage).toHaveBeenCalledWith(track)
    fireEvent.drop(marker, { dataTransfer: { types: ['Files'], files: [track, track] } })
    expect(page.problem?.error).toBe('multiple')
    fireEvent.drop(marker, { dataTransfer: { types: ['Files'], files: [new File([''], 'file.fit')] } })
    expect(page.problem?.error).toBe('file')
    fireEvent.drop(marker, {
      dataTransfer: { ...transfer, items: [{ kind: 'file', webkitGetAsEntry: () => ({ isDirectory: true }) }] },
    })
    expect(page.problem?.error).toBe('file')
    fireEvent.drop(marker, { dataTransfer: { types: ['text/uri-list'], files: [] } })
    allowed = false
    drop()
    expect(page.problem?.error).toBe('busy')
    expect(workers).toHaveLength(1)
    expect(internal).not.toHaveBeenCalled()
    expect(upload).not.toHaveBeenCalled()
    expect(openHub).not.toHaveBeenCalled()
    fireEvent.drop(marker, { dataTransfer: { types: ['application/skadia-activities'], files: [] } })
    expect(internal).toHaveBeenCalledOnce()
    fireEvent.drop(screen.getByTestId('hub'), { dataTransfer: transfer })
    expect(upload).toHaveBeenCalledWith([track])
  },
)

it('reserves the page while unavailable, leaving other routes alone', () => {
  const view = mount('/routes', false)
  drop()
  expect(unavailable).toHaveBeenCalledOnce()
  expect(openHub).not.toHaveBeenCalled()
  view.unmount()
  mount('/map/summits', false)
  drop()
  expect(upload).toHaveBeenCalledWith([track])
})

it('accepts only the last live replacement and checks tool availability again at completion', () => {
  const view = mount()
  pick()
  const original = preview()
  workers[0].reply({ preview: original })
  const selection = page.selection
  expect(singleSelectedLine(selection!)).toBe(original.lines[0])
  pick()
  drop()
  expect(workers[1].terminate).toHaveBeenCalledOnce()
  workers[1].reply({ preview: preview(2) })
  workers[2].reply({ error: 'xml' })
  expect(page.selection).toBe(selection)
  expect(page.problem?.error).toBe('xml')
  drop()
  allowed = false
  workers[3].reply({ preview: preview(2) })
  expect(page.problem?.error).toBe('busy')
  expect(page.selection).toBe(selection)
  allowed = true
  pick()
  act(() => page.cancel())
  workers[4].reply({ preview: preview(2) })
  expect(page.selection).toBe(selection)
  act(() => page.close())
  expect(page.open).toBe(false)
  expect(page.selection).toBe(selection)
  act(() => page.reopen())
  expect(page.open).toBe(true)
  act(() => page.remove())
  expect(page.selection).toBeNull()
  drop()
  view.unmount()
  expect(workers[5].terminate).toHaveBeenCalledOnce()
})

it('separates focus, visibility and ordered selection while keeping the source heights', () => {
  mount()
  drop()
  const data = preview(2)
  workers[0].reply({ preview: data })
  expect(singleSelectedLine(page.selection!)).toBeNull()
  act(() => {
    page.change({ kind: 'visibility', id: 1 })
    page.change({ kind: 'select', id: 1 })
    page.change({ kind: 'waypoints' })
  })
  expect(page.selection?.focused).toBe(0)
  expect(page.selection?.visible.has(1)).toBe(false)
  expect(page.selection?.showWaypoints).toBe(false)
  expect(singleSelectedLine(page.selection!)).toBe(data.lines[1])
  act(() => page.change({ kind: 'select', id: 0 }))
  expect(selectedLines(page.selection!)).toEqual([data.lines[1], data.lines[0]])
  expect(singleSelectedLine(page.selection!)).toBeNull()
  drop()
  workers[1].reply({ preview: preview(0) })
  act(() => page.change({ kind: 'all', selected: true }))
  expect(selectedLines(page.selection!)).toEqual([])
})

it('invalidates pending reads and passive state on session reset, including same-account login', () => {
  mount()
  drop()
  workers[0].reply({ preview: preview() })
  act(() => page.close())
  pick()
  act(() => resetAuthSession())
  expect(workers[1].terminate).toHaveBeenCalledOnce()
  workers[1].reply({ preview: preview() })
  expect(page.selection).toBeNull()
  expect(page.reading).toBe(false)
})

it('clears on pagehide and checks the session before accepting another file after a cached return', async () => {
  mount()
  drop()
  workers[0].reply({ preview: preview() })
  act(() => window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })))
  expect(page.selection).toBeNull()
  vi.mocked(refreshToken).mockResolvedValueOnce(true)
  await act(async () => {
    window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
    drop()
    expect(workers).toHaveLength(1)
  })
  expect(refreshToken).toHaveBeenCalledOnce()
  expect(page.selection).toBeNull()
  drop()
  expect(workers).toHaveLength(2)
})
