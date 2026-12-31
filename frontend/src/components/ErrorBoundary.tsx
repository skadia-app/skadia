import { Component, type ErrorInfo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

interface ErrorBoundaryLabels {
  viewLoadError: string
  retry: string
}

interface Props {
  children: ReactNode
  fallback?: ReactNode
  /** A change of this value, such as another address, gives a failed view another try. */
  resetKey?: string
  labels: ErrorBoundaryLabels
}

interface State {
  hasError: boolean
}

class ErrorBoundaryImpl extends Component<Props, State> {
  constructor(props: Props) {
    super(props)
    this.state = { hasError: false }
  }

  static getDerivedStateFromError(): State {
    return { hasError: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('[ErrorBoundary]', error, info.componentStack)
  }

  componentDidUpdate(prevProps: Props, prevState: State) {
    // Not for the update that brought the failure itself.
    if (prevState.hasError && this.state.hasError && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ hasError: false })
    }
  }

  render() {
    if (this.state.hasError) {
      if (this.props.fallback) return this.props.fallback
      return (
        <div
          role="alert"
          className="flex flex-col items-center justify-center h-full min-h-[200px] gap-3 p-6 text-center"
        >
          <svg className="w-10 h-10 text-red-400" fill="none" viewBox="0 0 24 24" stroke="currentColor">
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth={1.5}
              d="M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126zM12 15.75h.007v.008H12v-.008z"
            />
          </svg>
          <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {this.props.labels.viewLoadError}
          </p>
          <button
            onClick={() => this.setState({ hasError: false })}
            className="px-3 py-1.5 text-xs rounded-lg bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
          >
            {this.props.labels.retry}
          </button>
        </div>
      )
    }
    return this.props.children
  }
}

export default function ErrorBoundary(props: Omit<Props, 'labels'>) {
  const { t } = useTranslation()
  return (
    <ErrorBoundaryImpl
      {...props}
      labels={{
        viewLoadError: t('common.viewLoadError'),
        retry: t('common.retry'),
      }}
    />
  )
}
