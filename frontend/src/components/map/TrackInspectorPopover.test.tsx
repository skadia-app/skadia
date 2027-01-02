import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import type React from 'react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { TrackPreviewItem } from '@/api/heatmap'
import { i18n } from '@/i18n/i18n'
import { TrackInspectorPopover, type TrackInspectorPopoverProps } from './TrackInspectorPopover'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({
    user: undefined,
    locale: 'de',
    units: 'metric',
    setLocale: vi.fn(),
    setUnits: vi.fn(),
    isAdmin: false,
    isVerified: true,
    hasPassword: true,
    mustChangePassword: false,
  }),
}))

vi.mock('@/components/AuthenticatedImage', () => ({
  default: ({
    src,
    fallbackSrc,
    alt = '',
    className,
  }: {
    src: string
    fallbackSrc?: string
    alt?: string
    className?: string
  }) => <img src={src} data-fallback-src={fallbackSrc} alt={alt} className={className} />,
}))

function makeItem(overrides: Partial<TrackPreviewItem> = {}): TrackPreviewItem {
  return {
    id: 'act-1',
    track_ids: ['act-1'],
    title: 'Morning Loop',
    display_title: 'Morning Loop',
    title_auto: null,
    title_is_manual: true,
    started_at: '2026-05-10T08:30:00Z',
    timezone: 'Europe/Berlin',
    sport_type: 'cycling',
    sub_type: 'road',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    has_gps: true,
    start_city: 'Neustadt',
    end_city: 'Bergdorf',
    start_state: 'Bayern',
    start_country: 'Deutschland',
    distance_m: 42500,
    elevation_gain_m: 620,
    moving_time_s: 5400,
    elapsed_time_s: 5700,
    avg_speed_ms: 7.87,
    avg_heart_rate: 146,
    avg_power_w: 215,
    tags: [
      { id: 't1', name: 'Tempo', color: '#22C55E' },
      { id: 't2', name: 'Rennrad', color: '#3B82F6' },
    ],
    photo_count: 0,
    first_photo: null,
    bbox: [10.1, 49.1, 10.4, 49.3],
    ...overrides,
  }
}

function createContainerRef(width = 1024, height = 768): React.RefObject<HTMLDivElement | null> {
  const div = document.createElement('div')
  vi.spyOn(div, 'getBoundingClientRect').mockReturnValue({
    x: 0,
    y: 0,
    left: 0,
    top: 0,
    right: width,
    bottom: height,
    width,
    height,
    toJSON: () => ({}),
  })
  return { current: div }
}

function renderPopover(
  propOverrides: Partial<TrackInspectorPopoverProps> = {},
  containerSize: { width?: number; height?: number } = {},
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const containerRef = propOverrides.containerRef ?? createContainerRef(containerSize.width, containerSize.height)

  const props: TrackInspectorPopoverProps = {
    anchorPoint: { x: 200, y: 200 },
    containerRef,
    items: [makeItem()],
    total: 1,
    initialHitCount: 1,
    truncated: false,
    loading: false,
    loadingMore: false,
    error: null,
    onActiveActivityChange: vi.fn(),
    onZoomToTrack: vi.fn(),
    onLoadMore: vi.fn(),
    onRetry: vi.fn(),
    onClose: vi.fn(),
    ...propOverrides,
  }

  const result = render(
    <QueryClientProvider client={queryClient}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter>
          <TrackInspectorPopover {...props} />
        </MemoryRouter>
      </I18nextProvider>
    </QueryClientProvider>,
  )

  return { ...result, props, containerRef }
}

describe('TrackInspectorPopover', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('renders TrackPreviewCard directly for single hit, omits photo when first_photo is null, and links to activity', () => {
    renderPopover({
      items: [
        makeItem({
          id: 'single-42',
          title: 'Solo Ride',
          display_title: 'Solo Ride',
          first_photo: null,
          photo_count: 0,
        }),
      ],
      total: 1,
      initialHitCount: 1,
    })

    const card = screen.getByTestId('track-preview-card')
    expect(card).toBeInTheDocument()
    expect(screen.queryByTestId('track-inspector-row-single-42')).not.toBeInTheDocument()
    expect(within(card).queryByRole('img')).not.toBeInTheDocument()

    // Elevation gain formatted without double '+'
    expect(within(card).getByText('+620 m')).toBeInTheDocument()
    expect(card.textContent).not.toContain('++620')

    const titleLink = within(card).getByRole('link', { name: 'Solo Ride' })
    expect(titleLink).toHaveAttribute('href', '/activities/single-42')

    const openLink = within(card).getByRole('link', { name: 'Aktivität öffnen' })
    expect(openLink).toHaveAttribute('href', '/activities/single-42')
  })

  it('shows 1/5 photo counter badge when photo_count is 5 and renders AuthenticatedImage', () => {
    renderPopover({
      items: [
        makeItem({
          id: 'photo-1',
          photo_count: 5,
          first_photo: {
            id: 'p1',
            is_video: false,
            thumb_url: '/photos/p1/thumb',
            card_url: '/photos/p1/card',
            preview_url: '/photos/p1/preview',
          },
        }),
      ],
      total: 1,
      initialHitCount: 1,
    })

    const img = document.querySelector('img')
    expect(img).toHaveAttribute('src', '/photos/p1/card')
    expect(screen.getByText('1/5')).toBeInTheDocument()
  })

  it('renders multi-hit list, shows truncated 500+ count badge, previews on hover, and keeps pinned selection after mouseleave', () => {
    vi.useFakeTimers()
    const itemA = makeItem({ id: 'a1', title: 'Alpha Ride', display_title: 'Alpha Ride' })
    const itemB = makeItem({ id: 'b2', title: 'Beta Ride', display_title: 'Beta Ride' })

    const { props } = renderPopover({
      items: [itemA, itemB],
      total: 500,
      initialHitCount: 500,
      truncated: true,
    })

    expect(screen.getByText('500+ Aktivitäten')).toBeInTheDocument()

    const rowA = screen.getByTestId('track-inspector-row-a1')
    const rowB = screen.getByTestId('track-inspector-row-b2')

    // Hover opens adjacent preview & triggers onActiveActivityChange
    fireEvent.mouseEnter(rowA)
    expect(screen.getByTestId('track-preview-card')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('track-preview-card')).getByRole('link', { name: 'Alpha Ride' }),
    ).toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('a1')

    // Leaving into hover bridge cancels leave timer and keeps preview alive
    fireEvent.mouseLeave(rowA)
    fireEvent.mouseEnter(screen.getByTestId('track-inspector-hover-bridge'))
    act(() => {
      vi.advanceTimersByTime(200)
    })
    expect(screen.getByTestId('track-preview-card')).toBeInTheDocument()

    // Leaving bridge clears hover preview after 150ms
    fireEvent.mouseLeave(screen.getByTestId('track-inspector-hover-bridge'))
    act(() => {
      vi.advanceTimersByTime(150)
    })
    expect(screen.queryByTestId('track-preview-card')).not.toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith(null)

    // Clicking row B pins it so mouseleave keeps preview & highlight alive
    fireEvent.mouseEnter(rowB)
    fireEvent.click(rowB)
    fireEvent.mouseLeave(rowB)
    act(() => {
      vi.advanceTimersByTime(200)
    })
    expect(screen.getByTestId('track-preview-card')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('track-preview-card')).getByRole('link', { name: 'Beta Ride' }),
    ).toBeInTheDocument()
    expect(screen.getByLabelText('Auswahl fixiert')).toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('b2')
  })

  it('ignores hover in narrow viewport (< 640px), opens inline preview on click, and returns via Back to list', () => {
    const itemA = makeItem({ id: 'm1', title: 'Mobile Track', display_title: 'Mobile Track' })
    const itemB = makeItem({ id: 'm2', title: 'Second Track', display_title: 'Second Track' })

    const { props } = renderPopover(
      {
        items: [itemA, itemB],
        total: 2,
        initialHitCount: 2,
      },
      { width: 375, height: 667 },
    )

    const rowA = screen.getByTestId('track-inspector-row-m1')
    fireEvent.mouseEnter(rowA)
    expect(screen.queryByTestId('track-preview-card')).not.toBeInTheDocument()

    fireEvent.click(rowA)
    expect(screen.getByTestId('track-preview-card')).toBeInTheDocument()
    expect(screen.queryByTestId('track-inspector-row-m2')).not.toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('m1')

    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Liste' }))
    expect(screen.queryByTestId('track-preview-card')).not.toBeInTheDocument()
    expect(screen.getByTestId('track-inspector-row-m1')).toBeInTheDocument()
    expect(screen.getByTestId('track-inspector-row-m2')).toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith(null)
  })

  it('renders Load more button when items.length < total and hides it once all items are loaded', () => {
    const itemA = makeItem({ id: 'p1', title: 'Track 1', display_title: 'Track 1' })
    const itemB = makeItem({ id: 'p2', title: 'Track 2', display_title: 'Track 2' })
    const onLoadMore = vi.fn()

    const { rerender, props } = renderPopover({
      items: [itemA],
      total: 2,
      initialHitCount: 2,
      onLoadMore,
    })

    const loadMoreBtn = screen.getByRole('button', { name: 'Weitere laden (1/2)' })
    fireEvent.click(loadMoreBtn)
    expect(onLoadMore).toHaveBeenCalledTimes(1)

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    rerender(
      <QueryClientProvider client={queryClient}>
        <I18nextProvider i18n={i18n}>
          <MemoryRouter>
            <TrackInspectorPopover {...props} items={[itemA, itemB]} total={2} />
          </MemoryRouter>
        </I18nextProvider>
      </QueryClientProvider>,
    )

    expect(screen.queryByRole('button', { name: /Weitere laden/ })).not.toBeInTheDocument()
  })

  it('triggers onZoomToTrack(bbox) when Zoom to track is clicked', () => {
    const bbox: [number, number, number, number] = [11.0, 48.0, 11.5, 48.5]
    const { props } = renderPopover({
      items: [makeItem({ id: 'z1', bbox })],
      total: 1,
      initialHitCount: 1,
    })

    fireEvent.click(screen.getByRole('button', { name: 'Auf Track zoomen' }))
    expect(props.onZoomToTrack).toHaveBeenCalledTimes(1)
    expect(props.onZoomToTrack).toHaveBeenCalledWith(bbox)
  })

  it('calls onClose on Escape key and close button click', () => {
    const { props } = renderPopover({
      items: [makeItem({ id: 'c1' })],
      total: 1,
      initialHitCount: 1,
    })

    fireEvent.keyDown(window, { key: 'Escape' })
    expect(props.onClose).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(props.onClose).toHaveBeenCalledTimes(2)
  })

  it('navigates pinned selection with ArrowDown and ArrowUp keys', () => {
    const itemA = makeItem({ id: 'k1', title: 'Key 1', display_title: 'Key 1' })
    const itemB = makeItem({ id: 'k2', title: 'Key 2', display_title: 'Key 2' })
    const { props } = renderPopover({
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
    })

    fireEvent.keyDown(window, { key: 'ArrowDown' })
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('k1')

    fireEvent.keyDown(window, { key: 'ArrowDown' })
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('k2')

    fireEvent.keyDown(window, { key: 'ArrowUp' })
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('k1')
  })

  it('suppresses Escape and ArrowDown when suspendKeyboard is true or an aria-modal dialog is open', () => {
    const itemA = makeItem({ id: 's1', title: 'S1', display_title: 'S1' })
    const itemB = makeItem({ id: 's2', title: 'S2', display_title: 'S2' })
    const { props } = renderPopover({
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
      suspendKeyboard: true,
    })

    fireEvent.keyDown(window, { key: 'Escape' })
    fireEvent.keyDown(window, { key: 'ArrowDown' })
    expect(props.onClose).not.toHaveBeenCalled()
    expect(props.onActiveActivityChange).not.toHaveBeenCalledWith('s1')

    // Also verify aria-modal="true" DOM guard when suspendKeyboard is false.
    const modal = document.createElement('div')
    modal.setAttribute('role', 'dialog')
    modal.setAttribute('aria-modal', 'true')
    document.body.appendChild(modal)
    try {
      const { props: props2 } = renderPopover({
        items: [itemA, itemB],
        total: 2,
        initialHitCount: 2,
        suspendKeyboard: false,
      })
      fireEvent.keyDown(window, { key: 'Escape' })
      expect(props2.onClose).not.toHaveBeenCalled()
    } finally {
      modal.remove()
    }
  })

  it('stops ArrowDown propagation in capture phase and scrolls newly pinned row into view', () => {
    const itemA = makeItem({ id: 'cap1', title: 'Cap 1', display_title: 'Cap 1' })
    const itemB = makeItem({ id: 'cap2', title: 'Cap 2', display_title: 'Cap 2' })
    const containerRef = createContainerRef(1000, 700)
    const canvas = document.createElement('div')
    canvas.tabIndex = 0
    containerRef.current!.appendChild(canvas)
    document.body.appendChild(containerRef.current!)
    renderPopover({
      containerRef,
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
    })

    const row1 = screen.getByTestId('track-inspector-row-cap1')
    const scrollSpy = vi.fn()
    row1.scrollIntoView = scrollSpy

    const canvasKeyDown = vi.fn()
    canvas.addEventListener('keydown', canvasKeyDown)
    try {
      canvas.focus()
      fireEvent.keyDown(canvas, { key: 'ArrowDown' })
      expect(canvasKeyDown).not.toHaveBeenCalled()
      expect(scrollSpy).toHaveBeenCalledWith({ block: 'nearest' })
    } finally {
      containerRef.current!.remove()
    }
  })

  it('clears desktop hover preview when navigating rows with ArrowDown', () => {
    const itemA = makeItem({ id: 'h1', title: 'Hover 1', display_title: 'Hover 1' })
    const itemB = makeItem({ id: 'h2', title: 'Hover 2', display_title: 'Hover 2' })
    const { props } = renderPopover({
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
    })

    fireEvent.mouseEnter(screen.getByTestId('track-inspector-row-h1'))
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('h1')
    expect(within(screen.getByTestId('track-preview-card')).getByRole('link', { name: 'Hover 1' })).toBeInTheDocument()

    fireEvent.keyDown(window, { key: 'ArrowDown' })
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith('h2')
    expect(within(screen.getByTestId('track-preview-card')).getByRole('link', { name: 'Hover 2' })).toBeInTheDocument()
  })

  it('re-emits null active activity after a failed single-hit transition following multi-hit', () => {
    const itemA = makeItem({ id: 'm1', title: 'M1', display_title: 'M1' })
    const itemB = makeItem({ id: 'm2', title: 'M2', display_title: 'M2' })
    const onActiveActivityChange = vi.fn()
    const { rerender, props } = renderPopover({
      inspectionKey: 1,
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
      onActiveActivityChange,
    })
    expect(onActiveActivityChange).toHaveBeenLastCalledWith(null)
    onActiveActivityChange.mockClear()

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const wrap = (nextProps: Partial<TrackInspectorPopoverProps>) => (
      <QueryClientProvider client={queryClient}>
        <I18nextProvider i18n={i18n}>
          <MemoryRouter>
            <TrackInspectorPopover {...props} {...nextProps} />
          </MemoryRouter>
        </I18nextProvider>
      </QueryClientProvider>
    )

    // Single-hit starts loading at inspectionKey 2, then errors without any item loaded.
    rerender(wrap({ inspectionKey: 2, items: [], total: 0, initialHitCount: 1, loading: true, error: null }))
    rerender(wrap({ inspectionKey: 2, items: [], total: 0, initialHitCount: 1, loading: false, error: 'boom' }))
    expect(onActiveActivityChange).toHaveBeenLastCalledWith(null)
  })

  it('ignores Escape and ArrowDown when a menu overlay or external control owns focus', () => {
    const itemA = makeItem({ id: 'mn1', title: 'Menu 1', display_title: 'Menu 1' })
    const itemB = makeItem({ id: 'mn2', title: 'Menu 2', display_title: 'Menu 2' })
    const { props } = renderPopover({
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
    })

    const menu = document.createElement('div')
    menu.setAttribute('role', 'menu')
    document.body.appendChild(menu)
    try {
      fireEvent.keyDown(window, { key: 'Escape' })
      fireEvent.keyDown(window, { key: 'ArrowDown' })
      expect(props.onClose).not.toHaveBeenCalled()
      expect(props.onActiveActivityChange).not.toHaveBeenLastCalledWith('mn1')
    } finally {
      menu.remove()
    }

    const externalButton = document.createElement('button')
    document.body.appendChild(externalButton)
    try {
      externalButton.focus()
      fireEvent.keyDown(externalButton, { key: 'Escape' })
      expect(props.onClose).not.toHaveBeenCalled()
    } finally {
      externalButton.remove()
    }
  })

  it('renders inline load error alert when Load more pagination fails', () => {
    const itemA = makeItem({ id: 'e1', title: 'Err 1', display_title: 'Err 1' })
    renderPopover({
      items: [itemA],
      total: 3,
      initialHitCount: 3,
      loading: false,
      loadingMore: false,
      error: 'network error',
    })

    expect(screen.getByRole('alert')).toHaveTextContent('Aktivitäten konnten nicht geladen werden')
    expect(screen.getByRole('button', { name: 'Weitere laden (1/3)' })).toBeInTheDocument()
  })

  it('resets pinned selection when inspectionKey changes at the same anchorPoint', () => {
    const itemA = makeItem({ id: 'r1', title: 'R1', display_title: 'R1' })
    const itemB = makeItem({ id: 'r2', title: 'R2', display_title: 'R2' })
    const { rerender, props } = renderPopover({
      anchorPoint: { x: 200, y: 200 },
      inspectionKey: 1,
      items: [itemA, itemB],
      total: 2,
      initialHitCount: 2,
    })

    fireEvent.click(screen.getByTestId('track-inspector-row-r1'))
    expect(screen.getByLabelText('Auswahl fixiert')).toBeInTheDocument()

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    rerender(
      <QueryClientProvider client={queryClient}>
        <I18nextProvider i18n={i18n}>
          <MemoryRouter>
            <TrackInspectorPopover {...props} inspectionKey={2} />
          </MemoryRouter>
        </I18nextProvider>
      </QueryClientProvider>,
    )

    expect(screen.queryByLabelText('Auswahl fixiert')).not.toBeInTheDocument()
    expect(props.onActiveActivityChange).toHaveBeenLastCalledWith(null)
  })
})
