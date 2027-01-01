import { afterEach, describe, expect, it, vi } from 'vitest'
import { announceVisibleTab, showBrowserNotification } from './browserNotifications'

let hidden = false

function show(visible: boolean) {
  hidden = !visible
  document.dispatchEvent(new Event('visibilitychange'))
}

describe('browser notifications', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    Reflect.deleteProperty(navigator, 'locks')
    Reflect.deleteProperty(document, 'hidden')
    hidden = false
  })

  it('holds the lock of a visible tab only while the tab is visible', async () => {
    let holders = 0
    const request = vi.fn(async (_name: string, _options: unknown, held: () => Promise<void>) => {
      holders++
      await held()
      holders--
    })
    Object.defineProperty(navigator, 'locks', { configurable: true, value: { request } })
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })

    const stop = announceVisibleTab()
    expect(holders).toBe(1)
    show(false)
    await vi.waitFor(() => expect(holders).toBe(0))
    show(true)
    expect(holders).toBe(1)
    stop()
    await vi.waitFor(() => expect(holders).toBe(0))
    show(true)
    expect(request).toHaveBeenCalledTimes(2)
  })

  it('brings Skadia to the front when a notice is clicked', () => {
    const close = vi.fn()
    const created: { onclick?: () => void }[] = []
    vi.stubGlobal(
      'Notification',
      class {
        onclick?: () => void
        close = close
        constructor() {
          created.push(this)
        }
      },
    )
    const focus = vi.spyOn(window, 'focus').mockImplementation(() => {})

    showBrowserNotification('Job done', 'job-1')
    created[0].onclick?.()

    expect(focus).toHaveBeenCalled()
    expect(close).toHaveBeenCalled()
  })
})
