import { lazy, Suspense } from 'react'
import { Navigate, Route, Routes } from 'react-router-dom'
import { Loading } from './ui'
import { AdminPage } from './features/admin/AdminPage'
import { ApprovalsPage } from './features/approvals/ApprovalsPage'
import { CalendarPage } from './features/calendar/CalendarPage'
import { FreezesPage } from './features/freezes/FreezesPage'
import { SchedulePage } from './features/schedules/SchedulePage'
import { ScheduleFormPage } from './features/schedules/ScheduleForm'
import { SchedulesPage } from './features/schedules/SchedulesPage'
import { InventoryPage } from './features/inventory/InventoryPage'
import { SecretsPage } from './features/secrets/SecretsPage'
import { OverviewPage } from './features/overview/OverviewPage'
import { StepHealthPage } from './features/stephealth/StepHealthPage'
import { JobPage } from './features/jobs/JobPage'
import { JobsPage } from './features/jobs/JobsPage'
import { QueuePage } from './features/queue/QueuePage'
import { RunPage } from './features/runs/RunPage'
import { RunsPage } from './features/runs/RunsPage'
import { ProfilePage } from './features/profile/ProfilePage'
import { ConfirmDevicePage } from './features/tokens/ConfirmDevicePage'
import { TokensPage } from './features/tokens/TokensPage'
import { ServicePage } from './features/service/ServicePage'
import { NotFound } from './shell/NotFound'

// The documentation text is large and only these screens read it: they load as their own chunk.
const HowToPage = lazy(() => import('./features/howto/HowToPage').then((module) => ({ default: module.HowToPage })))
const GuidePage = lazy(() => import('./features/howto/GuidePage').then((module) => ({ default: module.GuidePage })))
const ReferencePage = lazy(() => import('./features/reference/ReferencePage').then((module) => ({ default: module.ReferencePage })))

/** The whole route table. The sign-in address is handled by the session provider, not here. */
export function AppRoutes() {
  return (
    <Suspense fallback={<Loading />}>
      <Routes>
        <Route path="/" element={<OverviewPage />} />
        <Route path="/step-health" element={<StepHealthPage />} />
        <Route path="/jobs" element={<JobsPage />} />
        <Route path="/jobs/:id" element={<JobPage />} />
        <Route path="/runs" element={<RunsPage />} />
        <Route path="/runs/:id" element={<RunPage />} />
        <Route path="/queue" element={<QueuePage />} />
        <Route path="/approvals" element={<ApprovalsPage />} />
        <Route path="/schedules" element={<SchedulesPage />} />
        <Route path="/schedules/new" element={<ScheduleFormPage />} />
        <Route path="/schedules/:id" element={<SchedulePage />} />
        <Route path="/schedules/:id/edit" element={<ScheduleFormPage />} />
        <Route path="/freezes" element={<FreezesPage />} />
        <Route path="/calendar" element={<CalendarPage />} />
        <Route path="/versions" element={<Navigate to="/" replace />} />
        <Route path="/services/:name" element={<ServicePage />} />
        <Route path="/inventory" element={<InventoryPage />} />
        <Route path="/secrets" element={<SecretsPage />} />
        <Route path="/cli" element={<TokensPage />} />
        <Route path="/cli/confirm" element={<ConfirmDevicePage />} />
        <Route path="/how-to" element={<HowToPage />} />
        <Route path="/how-to/:guide" element={<GuidePage />} />
        <Route path="/reference" element={<ReferencePage />} />
        <Route path="/reference/:id" element={<ReferencePage />} />
        <Route path="/profile" element={<ProfilePage />} />
        <Route path="/admin/freezes" element={<Navigate to="/freezes" replace />} />
        <Route path="/admin/secrets" element={<Navigate to="/secrets" replace />} />
        <Route path="/admin/:section?" element={<AdminPage />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
    </Suspense>
  )
}
