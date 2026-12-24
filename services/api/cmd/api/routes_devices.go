package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountDeviceRoutes registers the push device, hardware and notification
// routes. It expects the authenticated /api/v1 router.
func mountDeviceRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler) {
	// Mobile: Device Registration (FCM/APNs)
	r.Post("/devices/register", h.RegisterDevice)
	r.Get("/devices", h.ListDevices)
	r.Delete("/devices/{id}", h.DeleteDevice)

	// Hardware (Devices & Sensors)
	r.Get("/hardware", h.ListHardware)
	r.Post("/hardware/merge", h.MergeHardware)
	r.Get("/hardware/{id}", h.GetHardware)
	r.Patch("/hardware/{id}", h.PatchHardware)
	r.Delete("/hardware/{id}", h.DeleteHardware)
	r.Get("/hardware/{id}/activities", h.ListHardwareActivities)
	r.Get("/hardware/{id}/value-rules", h.ListDeviceValueRules)
	r.With(middleware.RateLimitPerUserProblem(authRL, "value-rules-apply:", 10.0/60, 5)).
		Post("/hardware/{id}/value-rules/apply", h.ApplyDeviceValueRules)
	r.Put("/hardware/{id}/value-rules/{metric}", h.PutDeviceValueRule)
	r.Delete("/hardware/{id}/value-rules/{metric}", h.DeleteDeviceValueRule)

	// Notifications
	r.Get("/notifications", h.ListNotifications)
	r.Get("/notifications/unread-count", h.GetUnreadCount)
	r.Post("/notifications/read-all", h.MarkAllNotificationsRead)
	r.Post("/notifications/{id}/read", h.MarkNotificationRead)
	r.Delete("/notifications", h.DeleteAllNotifications)
	r.Delete("/notifications/{id}", h.DeleteNotification)
}
