import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { ReactQueryDevtools } from '@tanstack/react-query-devtools'
import { BrowserRouter } from 'react-router-dom'
import './index.css'
import App, { LoadingSpinner } from './App'
import { initialLanguageReady } from './i18n/i18n'
import { I18nProvider } from './i18n/I18nProvider'
import { initVisibilityRefresh, initAuthSync } from './lib/auth'
import { queryClient } from './lib/queryClient'

const root = document.getElementById('root')
if (!root) throw new Error('Root element not found')

initAuthSync()
initVisibilityRefresh()

const app = createRoot(root)
app.render(
  <div className="grid min-h-screen place-items-center">
    <LoadingSpinner />
  </div>,
)
void initialLanguageReady.then(() =>
  app.render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <I18nProvider>
            <App />
          </I18nProvider>
        </BrowserRouter>
        <ReactQueryDevtools initialIsOpen={false} />
      </QueryClientProvider>
    </StrictMode>,
  ),
)
