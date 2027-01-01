/** Notifications of this browser about background jobs that have finished. */

/** Held by every tab of Skadia that is visible, so that hidden tabs stay quiet. */
const VISIBLE_TAB_LOCK = 'skadia-visible-tab'

/** Per account: a second one in the same browser does not inherit the switch. */
const preferenceKey = (userId: string) => `skadia-job-notifications:${userId}`

export type NotificationSupport = 'supported' | 'insecure' | 'unsupported'

export function notificationSupport(): NotificationSupport {
  // Browsers only hand out the permission to pages served over HTTPS or from localhost.
  if (window.isSecureContext === false) return 'insecure'
  if (!('Notification' in window)) return 'unsupported'
  // Some browsers have the constructor and refuse every call of it. Without the
  // permission, the call shows nothing and asks for nothing.
  if (Notification.permission !== 'granted') {
    try {
      new Notification('').close()
    } catch {
      return 'unsupported'
    }
  }
  return 'supported'
}

/** On once the user has switched it on here, for as long as the browser allows it. */
export function jobNotificationsOn(userId: string | undefined): boolean {
  return (
    userId !== undefined &&
    window.isSecureContext !== false &&
    'Notification' in window &&
    Notification.permission === 'granted' &&
    localStorage.getItem(preferenceKey(userId)) === 'on'
  )
}

export function setJobNotifications(userId: string, on: boolean): void {
  if (on) localStorage.setItem(preferenceKey(userId), 'on')
  else localStorage.removeItem(preferenceKey(userId))
}

/**
 * False where the browser does not let a page show a notification itself.
 * Notices with the same tag replace each other, also across tabs.
 */
export function showBrowserNotification(title: string, tag?: string): boolean {
  try {
    const notification = new Notification(title, { icon: '/icon-192.png', tag })
    notification.onclick = () => {
      window.focus()
      notification.close()
    }
    return true
  } catch {
    return false
  }
}

/** Shows the notice unless Skadia is visible in another tab. */
export async function notifyUnlessVisible(title: string, tag: string): Promise<void> {
  const locks = await navigator.locks?.query()
  if (locks?.held?.some(lock => lock.name === VISIBLE_TAB_LOCK)) return
  showBrowserNotification(title, tag)
}

/** Tells the other tabs while this one is visible. Returns how to stop. */
export function announceVisibleTab(): () => void {
  if (!navigator.locks) return () => {}
  let release: (() => void) | null = null
  let stopped = false
  function update() {
    if (stopped || document.hidden) {
      release?.()
      release = null
    } else if (!release) {
      const held = new Promise<void>(resolve => {
        release = resolve
      })
      void navigator.locks.request(VISIBLE_TAB_LOCK, { mode: 'shared' }, () => held)
    }
  }
  document.addEventListener('visibilitychange', update)
  update()
  return () => {
    stopped = true
    document.removeEventListener('visibilitychange', update)
    update()
  }
}
