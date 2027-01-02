import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Routes, Route, Navigate, useNavigate, useSearchParams, useLocation } from 'react-router-dom'
import { apiClient } from '@/api/client'
import { ThemeProvider } from '@/lib/theme'
import { AccentColorProvider } from '@/lib/accentColor'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import { importReasonLabel, importRequestReason } from '@/lib/importDiagnostics'
import { ToastProvider, useToast } from '@/lib/toast'
import { ModalProvider } from '@/lib/modal'
import ConfirmModal from '@/components/ConfirmModal'
import Layout from '@/components/Layout'
import { DictationProvider } from '@/components/dictation/DictationProvider'
import AuthGuard from '@/components/AuthGuard'
import { AdminGuard } from '@/components/AdminGuard'
import { MustChangePasswordGuard } from '@/components/MustChangePasswordGuard'
import { UserProviderLayout } from '@/providers/UserProvider'
import ErrorBoundary from '@/components/ErrorBoundary'
import { GpxFileBoundary } from '@/components/GpxFileBoundary'
import { syncGpxHandoffLocation } from '@/lib/gpx/handoff'
import { ToastContainer } from '@/components/Toast'
import { ModalContainer } from '@/components/Modal'
import { isLicensesPath, LICENSES_PATH } from '@/lib/publicPaths'
import { MapActivityRoutes } from '@/pages/map/tourSearch/MapActivityRoutes'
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

function InvalidImportLink() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const reported = useRef(false)
  useEffect(() => {
    if (reported.current) return
    reported.current = true
    addToast({ type: 'error', title: t('app.invalidImportLink'), duration: 0 })
  }, [addToast, t])
  return <Navigate to="/" replace />
}

function ImportRedirect() {
  const [params] = useSearchParams()
  const url = params.get('url')
  if (
    params.size !== 1 ||
    !url ||
    !/^https?:\/\/[^/?#]/i.test(url) ||
    /[\s\\\p{Cc}]|%(?![\da-f]{2})/iu.test(url) ||
    !URL.canParse(url)
  ) {
    return <InvalidImportLink />
  }
  const source = new URL(url)
  if (source.username || source.password || source.port === '0') return <InvalidImportLink />
  return <ImportConfirmation key={url} url={url} origin={source.origin} />
}

function ImportConfirmation({ url, origin }: { url: string; origin: string }) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const { addToast } = useToast()
  const [pending, setPending] = useState(false)
  const request = useRef<AbortController | null>(null)
  useEffect(() => () => request.current?.abort(), [])

  async function confirmImport() {
    if (request.current) return
    const controller = new AbortController()
    request.current = controller
    setPending(true)
    try {
      const result = await apiClient<{ activity?: { id: string } }>('/import/from-url', {
        method: 'POST',
        body: { url },
        signal: controller.signal,
      })
      if (controller.signal.aborted) return
      navigate(result?.activity?.id ? `/activities/${result.activity.id}` : '/', { replace: true })
    } catch (error) {
      if (controller.signal.aborted) return
      addToast({
        type: 'error',
        title: t('importsPage.log.importFailed'),
        message: importReasonLabel(importRequestReason(error), t),
        duration: 0,
      })
      navigate('/', { replace: true })
    }
  }

  return (
    <ConfirmModal
      title={t('app.importLinkTitle')}
      message={t('app.importLinkMessage')}
      confirmLabel={pending ? t('app.importingFile') : t('importsPage.steps.import')}
      confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
      isPending={pending}
      onConfirm={confirmImport}
      onClose={() => {
        if (!request.current) navigate('/', { replace: true })
      }}
    >
      <bdi className="block break-all text-sm font-medium">{origin}</bdi>
    </ConfirmModal>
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

function PageBoundary({ children }: { children: React.ReactNode }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { pathname } = useLocation()
  useEffect(() => {
    syncGpxHandoffLocation(pathname)
  }, [pathname])
  return (
    <GpxFileBoundary onUnavailable={() => addToast({ type: 'warning', title: t('gpx.unavailable') })}>
      <ErrorBoundary>{children}</ErrorBoundary>
    </GpxFileBoundary>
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
              <PageBoundary>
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
                          <Route
                            path="/"
                            element={
                              <DictationProvider>
                                <Layout />
                              </DictationProvider>
                            }
                          >
                            <Route index element={<Navigate to="/dashboard" replace />} />
                            <Route path="dashboard" element={<DashboardPage />} />
                            <Route path="photos" element={<PhotoGalleryPage />} />
                            <Route path="activities" element={<ActivitiesPage />} />
                            <Route path="activities/manual" element={<ManualActivityPage />} />
                            <Route path="activities/compare" element={<ActivityComparisonPage />} />
                            <Route path="activities/group/:groupId" element={<RecordingGroupPage />} />
                            <Route path="fusion" element={<FusionPage />} />
                            <Route element={<MapActivityRoutes />}>
                              <Route path="activities/:id" element={<ActivityDetailPage />} />
                              <Route path="map" element={<MapPage />} />
                            </Route>
                            <Route path="activities/:id/edit" element={<ActivityEditorPage />} />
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
              </PageBoundary>
            </GlobalSportSettingsProvider>
            <ModalContainer />
          </AccentColorProvider>
          <ToastContainer />
        </ModalProvider>
      </ToastProvider>
    </ThemeProvider>
  )
}
