import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import { jobNotificationsOn } from '@/lib/browserNotifications'
import { ToastProvider } from '@/lib/toast'
import { NotificationSettingsSection } from './NotificationSettingsSection'

vi.mock('@/api/client', () => ({ apiClient: vi.fn(async () => []) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', user: { user_id: 'user-a' } }) }))

const shown = vi.fn()

/** A browser that answers the permission prompt with `answer`. */
function browser(
  answer: NotificationPermission,
  { canShow = true, permission = 'default' as NotificationPermission } = {},
) {
  const requestPermission = vi.fn(async () => {
    Fake.permission = answer
    return answer
  })
  class Fake {
    static permission = permission
    static requestPermission = requestPermission
    constructor(title: string) {
      if (!canShow) throw new TypeError('Illegal constructor')
      shown(title)
    }
    close() {}
  }
  vi.stubGlobal('Notification', Fake)
  return requestPermission
}

function renderSection() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <I18nProvider>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <NotificationSettingsSection />
        </ToastProvider>
      </QueryClientProvider>
    </I18nProvider>,
  )
}

const jobs = () => screen.getByRole('switch', { name: 'Enable Finished jobs' })

describe('NotificationSettingsSection', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    localStorage.clear()
    await i18n.changeLanguage('en')
  })
  afterEach(() => vi.unstubAllGlobals())

  it('asks for the permission only when the switch is turned on', async () => {
    const requestPermission = browser('granted')
    renderSection()
    expect(jobs()).not.toBeChecked()
    expect(requestPermission).not.toHaveBeenCalled()

    await userEvent.click(jobs())

    await waitFor(() => expect(jobs()).toBeChecked())
    expect(requestPermission).toHaveBeenCalledTimes(1)
    expect(shown).toHaveBeenCalledWith('Notifications are on')
    expect(jobNotificationsOn('user-a')).toBe(true)
    // A second account of this browser does not inherit the switch.
    expect(jobNotificationsOn('user-b')).toBe(false)

    await userEvent.click(jobs())
    expect(jobs()).not.toBeChecked()
    expect(jobNotificationsOn('user-a')).toBe(false)
    expect(requestPermission).toHaveBeenCalledTimes(1)
  })

  it('says why the switch stays off when the browser denies', async () => {
    browser('denied')
    renderSection()

    await userEvent.click(jobs())

    expect(await screen.findByRole('status')).toHaveTextContent('The browser blocks notifications for this site')
    expect(jobs()).not.toBeChecked()
  })

  it('stays off without a notice when the prompt is closed', async () => {
    browser('default')
    renderSection()

    await userEvent.click(jobs())

    expect(jobs()).not.toBeChecked()
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('says at once that the permission is refused', () => {
    localStorage.setItem('skadia-job-notifications:user-a', 'on')
    browser('denied', { permission: 'denied' })
    renderSection()

    expect(screen.getByRole('status')).toHaveTextContent('The browser blocks notifications for this site')
    expect(jobs()).not.toBeChecked()
  })

  it('asks for nothing where the browser cannot show a notification itself', () => {
    const requestPermission = browser('granted', { canShow: false })
    renderSection()

    expect(jobs()).toBeDisabled()
    expect(screen.getByRole('status')).toHaveTextContent('This browser cannot show these notifications')
    expect(screen.getByRole('status')).not.toHaveTextContent('HTTPS')
    expect(requestPermission).not.toHaveBeenCalled()
  })

  it('stays off when the browser refuses the confirmation', async () => {
    browser('granted', { canShow: false, permission: 'granted' })
    renderSection()

    await userEvent.click(jobs())

    expect(await screen.findByRole('status')).toHaveTextContent('This browser cannot show these notifications')
    expect(jobs()).not.toBeChecked()
  })

  it('names HTTPS on a page served without it', () => {
    browser('granted')
    vi.stubGlobal('isSecureContext', false)
    renderSection()

    expect(jobs()).toBeDisabled()
    expect(screen.getByRole('status')).toHaveTextContent('They need HTTPS')
  })

  it('locks the switch in a browser without notifications', () => {
    renderSection()

    expect(jobs()).toBeDisabled()
    expect(screen.getByRole('status')).toHaveTextContent('This browser cannot show these notifications')
  })

  it('offers no switches for notifications that are never sent', () => {
    browser('default')
    renderSection()

    expect(screen.getAllByRole('switch')).toHaveLength(1)
  })
})
