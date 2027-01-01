package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// secrets encrypts the credentials in the database, nil without a key.
func (h *Handler) secrets() *secretstore.Ring {
	if h == nil || h.Config == nil {
		return nil
	}
	return h.Config.Secrets
}

// requireEncryptionKey answers a request that stores a credential and returns
// false if there is no key to encrypt it with.
func (h *Handler) requireEncryptionKey(w http.ResponseWriter, r *http.Request) bool {
	if h.secrets().CanSeal() {
		return true
	}
	writeMissingEncryptionKey(w, r)
	return false
}

func writeMissingEncryptionKey(w http.ResponseWriter, r *http.Request) {
	httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "ENCRYPTION_KEY is not set", "encryption_not_configured", r.URL.Path)
}
