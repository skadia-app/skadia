import { createContext, useContext, useState, useCallback, ReactNode } from 'react'

export type ToastType = 'success' | 'error' | 'warning' | 'info'

export interface ToastAction {
  label: string
  onClick: () => void
}

export interface Toast {
  id: string
  type: ToastType
  title: string
  message?: string
  /** Milliseconds until ToastContainer closes the shown toast; 0 keeps it open. */
  duration?: number
  group?: string
  action?: ToastAction
}

interface ToastContextType {
  toasts: Toast[]
  addToast: (toast: Omit<Toast, 'id'>) => string | (() => void)
  removeToast: (id: string) => void
  clearGroup: (group: string) => void
}

const ToastContext = createContext<ToastContextType | null>(null)

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([])

  const removeToast = useCallback((id: string) => {
    setToasts(prev => prev.filter(t => t.id !== id))
  }, [])

  const clearGroup = useCallback((group: string) => {
    setToasts(prev => prev.filter(t => t.group !== group))
  }, [])

  const addToast = useCallback((toast: Omit<Toast, 'id'>) => {
    const id = `toast-${Date.now()}-${Math.random().toString(36).slice(2, 11)}`
    setToasts(prev => [...prev, { ...toast, id }])
    return id
  }, [])

  return <ToastContext.Provider value={{ toasts, addToast, removeToast, clearGroup }}>{children}</ToastContext.Provider>
}

export function useToast() {
  const context = useContext(ToastContext)
  if (!context) {
    throw new Error('useToast must be used within ToastProvider')
  }
  return context
}

/** Optional variant that returns null when rendered outside ToastProvider (e.g. unit tests). */
export function useOptionalToast() {
  return useContext(ToastContext)
}
