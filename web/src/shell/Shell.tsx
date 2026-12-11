import { AssistantPanel } from '../features/assistant/AssistantPanel'
import { AssistantProvider } from '../features/assistant/AssistantProvider'
import { ErrorBoundary } from './ErrorBoundary'
import { Sidebar } from './Sidebar'
import './shell.css'
import { AppRoutes } from '../routes'

export function Shell() {
  return (
    <ErrorBoundary>
      <AssistantProvider>
        <div className="shell">
          <Sidebar />
          <main className="shell-main">
            <div className="shell-page">
              <AppRoutes />
            </div>
          </main>
          <AssistantPanel />
        </div>
      </AssistantProvider>
    </ErrorBoundary>
  )
}
