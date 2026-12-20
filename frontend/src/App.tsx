import { lazy, Suspense, useEffect, useEffectEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { Routes, Route, Navigate, useNavigate, useSearchParams, useLocation } from 'react-router-dom'
import { apiClient } from '@/api/client'
import { ThemeProvider } from '@/lib/theme'
import { AccentColorProvider } from '@/lib/accentColor'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import { importReasonLabel, importRequestReason } from '@/lib/importDiagnostics'
import { ToastProvider, useToast } from '@/lib/toast'
import { ModalProvider } from '@/lib/modal'
import Layout from '@/components/Layout'
import AuthGuard from '@/components/AuthGuard'
import { AdminGuard } from '@/components/AdminGuard'
import { MustChangePasswordGuard } from '@/components/MustChangePasswordGuard'
import { UserProviderLayout } from '@/providers/UserProvider'
import ErrorBoundary from '@/components/ErrorBoundary'
import { ToastContainer } from '@/components/Toast'
import { ModalContainer } from '@/components/Modal'
import { isLicensesPath, LICENSES_PATH } from '@/lib/publicPaths'
import PublicLayout from '@/components/auth/PublicLayout'

// Lazy-loaded pages (route-based code splitting)
const DashboardPage = lazy(() => import('@/pages/DashboardPage'))
const PhotoGalleryPage = lazy(() => import('@/pages/PhotoGalleryPage'))
const ActivitiesPage = lazy(() => import('@/pages/ActivitiesPage'))
const ActivityDetailPage = lazy(() => import('@/pages/ActivityDetailPage'))
const MapPage = lazy(() => import('@/pages/MapPage'))
const SegmentsPage = lazy(() => import('@/pages/SegmentsPage'))
const SegmentDetailPage = lazy(() => import('@/pages/SegmentDetailPage'))
const GearPage = lazy(() => import('@/pages/GearPage'))
const GearDetailPage = lazy(() => import('@/pages/GearDetailPage'))
const TagsPage = lazy(() => import('@/pages/TagsPage'))
const WorkshopPage = lazy(() => import('@/pages/WorkshopPage'))
const WorkshopReprocessPage = lazy(() => import('@/pages/WorkshopReprocessPage'))
const WorkshopTasksPage = lazy(() => import('@/pages/WorkshopTasksPage'))
const PhysiologicalProfilePage = lazy(() => import('@/pages/PhysiologicalProfilePage'))
const CalendarPage = lazy(() => import('@/pages/CalendarPage'))
const SettingsPage = lazy(() => import('@/pages/SettingsPage'))
const PrivacySettingsPage = lazy(() => import('@/pages/PrivacySettingsPage'))
const AutomationRulesPage = lazy(() => import('@/pages/AutomationRulesPage'))
const DocumentReviewPage = lazy(() => import('@/pages/DocumentReviewPage'))
const SummitCollectionPage = lazy(() => import('@/pages/SummitCollectionPage'))
const ActivityEditorPage = lazy(() => import('@/pages/ActivityEditorPage'))
const AnalyticsPage = lazy(() => import('@/pages/AnalyticsPage'))
const TrainingTab = lazy(() => import('@/pages/analytics/TrainingTab'))
const HealthTab = lazy(() => import('@/pages/analytics/HealthTab'))
const StatsTab = lazy(() => import('@/pages/analytics/StatsTab'))
const InsightsTab = lazy(() => import('@/pages/analytics/InsightsTab'))
const LicensesPage = lazy(() => import('@/pages/LicensesPage'))
const LoginPage = lazy(() => import('@/pages/LoginPage'))
const RegisterPage = lazy(() => import('@/pages/RegisterPage'))
const ForgotPasswordPage = lazy(() => import('@/pages/ForgotPasswordPage'))
const ResetPasswordPage = lazy(() => import('@/pages/ResetPasswordPage'))
const VerifyEmailPage = lazy(() => import('@/pages/VerifyEmailPage'))
const CallbackPage = lazy(() => import('@/pages/CallbackPage'))
const ConfirmEmailChangePage = lazy(() => import('@/pages/auth/ConfirmEmailChangePage'))
const CancelDeletionPage = lazy(() => import('@/pages/auth/CancelDeletionPage'))
const ActivityComparisonPage = lazy(() => import('@/pages/ActivityComparisonPage'))
const FusionPage = lazy(() => import('@/pages/FusionPage'))
const ChatPage = lazy(() => import('@/pages/ChatPage'))
const FusionQueuePage = lazy(() => import('@/pages/FusionQueuePage'))
const RoutesPage = lazy(() => import('@/pages/RoutesPage'))
const TargetObjectsPage = lazy(() => import('@/pages/TargetObjectsPage'))
const TargetObjectDetailPage = lazy(() => import('@/pages/TargetObjectDetailPage'))
const TargetCollectionsPage = lazy(() => import('@/pages/TargetCollectionsPage'))
const TargetCollectionDetailPage = lazy(() => import('@/pages/TargetCollectionDetailPage'))
const ImportsPage = lazy(() => import('@/pages/ImportsPage'))
const DeviceListPage = lazy(() => import('@/pages/DeviceListPage'))
const DeviceDetailPage = lazy(() => import('@/pages/DeviceDetailPage'))
const ManualActivityPage = lazy(() => import('@/pages/ManualActivityPage'))
// AdminUsersPage is now embedded in AdminSettingsTab (Settings → Admin tab)
const AdminAuditLogPage = lazy(() => import('@/pages/admin/AdminAuditLogPage'))
const WorkoutsPage = lazy(() => import('@/pages/WorkoutsPage'))
const WorkoutDetailPage = lazy(() => import('@/pages/WorkoutDetailPage'))
const RecordingGroupPage = lazy(() => import('@/pages/RecordingGroupPage'))
const PersonalRecordsTab = lazy(() => import('@/pages/analytics/PersonalRecordsTab'))

function ImportRedirect() {
  const { t } = useTranslation()
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()
  const url = searchParams.get('url')
  const { addToast } = useToast()
  const showError = useEffectEvent((error: unknown) => {
    addToast({
      type: 'error',
      title: t('importsPage.log.importFailed'),
      message: importReasonLabel(importRequestReason(error), t),
      duration: 0,
    })
  })

  useEffect(() => {
    if (!url) {
      navigate('/')
      return
    }
    apiClient<{ activity?: { id: string } }>('/import/from-url', {
      method: 'POST',
      body: { url },
    })
      .then(result => {
        if (result?.activity?.id) {
          navigate(`/activities/${result.activity.id}`)
        } else {
          navigate('/')
        }
      })
      .catch(error => {
        showError(error)
        navigate('/')
      })
  }, [url, navigate])

  return (
    <div className="flex items-center justify-center h-64">
      <p className="text-neutral-500">{t('app.importingActivity')}</p>
    </div>
  )
}

function RecordsRedirect() {
  const { search } = useLocation()
  return <Navigate to={`/analytics/records${search}`} replace />
}

function SettingsImportRedirect() {
  const [searchParams] = useSearchParams()
  const tab = searchParams.get('tab')

  if (tab === 'garmin' || tab === 'strava' || tab === 'komoot') {
    return <Navigate to={`/imports?source=${tab}`} replace />
  }

  if (tab === 'queue') {
    return <Navigate to="/imports?view=review" replace />
  }

  return <Navigate to="/imports?view=import" replace />
}

export function LoadingSpinner() {
  const { t } = useTranslation()

  return (
    <div className="flex h-full items-center justify-center" role="status" aria-label={t('common.loading')}>
      <div className="h-8 w-8 animate-spin rounded-full border-4 border-neutral-300 border-t-blue-600 dark:border-neutral-600 dark:border-t-blue-400" />
    </div>
  )
}

export default function App() {
  const { pathname } = useLocation()
  return (
    <ThemeProvider>
      <ToastProvider>
        <ModalProvider>
          <AccentColorProvider>
            <GlobalSportSettingsProvider>
              <ErrorBoundary>
                <Suspense fallback={<LoadingSpinner />}>
                  <Routes>
                    {/* Public routes */}
                    <Route element={<PublicLayout />}>
                      {/* The router also accepts encoded paths and repeated trailing slashes. */}
                      {isLicensesPath(pathname) && <Route path={LICENSES_PATH} element={<LicensesPage />} />}
                      <Route path="/login" element={<LoginPage />} />
                      <Route path="/register" element={<RegisterPage />} />
                      <Route path="/forgot-password" element={<ForgotPasswordPage />} />
                      <Route path="/reset-password" element={<ResetPasswordPage />} />
                      <Route path="/verify-email" element={<VerifyEmailPage />} />
                      <Route path="/callback" element={<CallbackPage />} />
                      <Route path="/confirm-email-change" element={<ConfirmEmailChangePage />} />
                      <Route path="/cancel-deletion" element={<CancelDeletionPage />} />
                    </Route>

                    {/* Protected routes */}
                    <Route element={<AuthGuard />}>
                      <Route element={<UserProviderLayout />}>
                        <Route element={<MustChangePasswordGuard />}>
                          <Route path="/" element={<Layout />}>
                            <Route index element={<Navigate to="/dashboard" replace />} />
                            <Route path="dashboard" element={<DashboardPage />} />
                            <Route path="photos" element={<PhotoGalleryPage />} />
                            <Route path="activities" element={<ActivitiesPage />} />
                            <Route path="activities/manual" element={<ManualActivityPage />} />
                            <Route path="activities/compare" element={<ActivityComparisonPage />} />
                            <Route path="activities/group/:groupId" element={<RecordingGroupPage />} />
                            <Route path="fusion" element={<FusionPage />} />
                            <Route path="activities/:id" element={<ActivityDetailPage />} />
                            <Route path="activities/:id/edit" element={<ActivityEditorPage />} />
                            <Route path="map" element={<MapPage />} />
                            <Route path="calendar" element={<CalendarPage />} />
                            <Route path="health" element={<Navigate to="/analytics/health" replace />} />
                            <Route path="analytics" element={<AnalyticsPage />}>
                              <Route index element={<Navigate to="/analytics/training" replace />} />
                              <Route path="training" element={<TrainingTab />} />
                              <Route path="health" element={<HealthTab />} />
                              <Route path="stats" element={<StatsTab />} />
                              <Route path="insights" element={<InsightsTab />} />
                              <Route path="records" element={<PersonalRecordsTab />} />
                              <Route path="summits" element={<SummitCollectionPage />} />
                            </Route>
                            <Route path="chat" element={<ChatPage />} />
                            <Route path="routes" element={<RoutesPage />} />
                            <Route path="objects" element={<TargetObjectsPage />} />
                            <Route path="objects/:kind/:id" element={<TargetObjectDetailPage />} />
                            <Route path="collections" element={<TargetCollectionsPage />} />
                            <Route path="collections/:id" element={<TargetCollectionDetailPage />} />
                            <Route path="segments" element={<SegmentsPage />} />
                            <Route path="segments/:id" element={<SegmentDetailPage />} />
                            <Route path="records" element={<RecordsRedirect />} />
                            <Route path="workouts" element={<WorkoutsPage />} />
                            <Route path="workouts/:id" element={<WorkoutDetailPage />} />
                            <Route path="workshop" element={<WorkshopPage />} />
                            <Route path="workshop/reprocess" element={<WorkshopReprocessPage />} />
                            <Route path="workshop/tasks" element={<WorkshopTasksPage />} />
                            <Route path="workshop/profile" element={<PhysiologicalProfilePage />} />
                            <Route path="workshop/tags" element={<TagsPage />} />
                            <Route path="gear" element={<GearPage />} />
                            <Route path="gear/:id" element={<GearDetailPage />} />
                            <Route path="hardware" element={<DeviceListPage />} />
                            <Route path="hardware/:type" element={<DeviceListPage />} />
                            <Route path="hardware/detail/:id" element={<DeviceDetailPage />} />
                            <Route path="settings" element={<SettingsPage />} />
                            <Route path="settings/privacy" element={<PrivacySettingsPage />} />
                            <Route
                              path="settings/enrichment"
                              element={<Navigate to="/settings?tab=analysen" replace />}
                            />
                            <Route path="workshop/rules" element={<AutomationRulesPage />} />
                            <Route path="workshop/document-review" element={<DocumentReviewPage />} />
                            <Route path="workshop/summits" element={<Navigate to="/analytics/summits" replace />} />
                            <Route path="map/summits" element={<SummitCollectionPage defaultView="map" />} />
                            <Route path="workshop/fusion" element={<FusionQueuePage />} />
                            <Route
                              path="workshop/import-queue"
                              element={<Navigate to="/imports?view=review" replace />}
                            />
                            <Route path="settings/rules" element={<Navigate to="/workshop/rules" replace />} />
                            <Route path="settings/tags" element={<TagsPage />} />
                            <Route path="settings/import" element={<SettingsImportRedirect />} />
                            <Route path="import/url" element={<ImportRedirect />} />
                            <Route path="queue" element={<Navigate to="/imports?view=review" replace />} />
                            <Route path="imports" element={<ImportsPage />} />

                            {/* Admin routes */}
                            <Route element={<AdminGuard />}>
                              <Route path="admin/users" element={<Navigate to="/settings?tab=admin" replace />} />
                              <Route path="admin/audit-log" element={<AdminAuditLogPage />} />
                            </Route>
                          </Route>
                        </Route>
                      </Route>
                    </Route>
                  </Routes>
                </Suspense>
              </ErrorBoundary>
            </GlobalSportSettingsProvider>
          </AccentColorProvider>
          <ToastContainer />
          <ModalContainer />
        </ModalProvider>
      </ToastProvider>
    </ThemeProvider>
  )
}
