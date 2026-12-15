package dataimport

import (
	"maps"
	"strings"
	"sync"

	"github.com/google/uuid"
)

func normalizeIDKey(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

// IDMap trackt old→new UUID Mappings für Cross-Server-Import.
// Concurrent-safe via sync.RWMutex.
type IDMap struct {
	mu           sync.RWMutex
	m            map[string]string
	sourceUserID string
	targetUserID string
}

// NewIDMap creates an IDMap that will always map sourceUserID to targetUserID.
func NewIDMap(sourceUserID, targetUserID string) *IDMap {
	return &IDMap{
		m:            make(map[string]string),
		sourceUserID: normalizeIDKey(sourceUserID),
		targetUserID: targetUserID,
	}
}

// Get returns the mapped ID for oldID, generating a new UUID if unseen.
// Empty string returns empty string (NULL FK passthrough).
// sourceUserID always maps to targetUserID.
func (m *IDMap) Get(oldID string) string {
	key := normalizeIDKey(oldID)
	if key == "" {
		return ""
	}
	if key == m.sourceUserID {
		return m.targetUserID
	}

	m.mu.RLock()
	newID, ok := m.m[key]
	m.mu.RUnlock()
	if ok {
		return newID
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// Double-check after acquiring write lock.
	if newID, ok = m.m[key]; ok {
		return newID
	}
	newID = uuid.New().String()
	m.m[key] = newID
	return newID
}

// Set explicitly maps oldID to newID (e.g. for cmMergeID, ShadowFS file IDs).
func (m *IDMap) Set(oldID, newID string) {
	key := normalizeIDKey(oldID)
	if key == "" {
		return
	}
	m.mu.Lock()
	m.m[key] = newID
	m.mu.Unlock()
}

// Clone returns an isolated copy of the current mapping state. Callers can use
// it for speculative row preparation and merge it only after the row is durable.
func (m *IDMap) Clone() *IDMap {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := &IDMap{
		m:            make(map[string]string, len(m.m)),
		sourceUserID: m.sourceUserID,
		targetUserID: m.targetUserID,
	}
	maps.Copy(out.m, m.m)
	return out
}

// MergeFrom copies mappings from other into m.
func (m *IDMap) MergeFrom(other *IDMap) {
	other.mu.RLock()
	snapshot := make(map[string]string, len(other.m))
	maps.Copy(snapshot, other.m)
	other.mu.RUnlock()

	m.mu.Lock()
	maps.Copy(m.m, snapshot)
	m.mu.Unlock()
}

// GetIfExists returns the mapping for oldID only if it already exists.
// sourceUserID always resolves to (targetUserID, true).
func (m *IDMap) GetIfExists(oldID string) (string, bool) {
	key := normalizeIDKey(oldID)
	if key == "" {
		return "", false
	}
	if key == m.sourceUserID {
		return m.targetUserID, true
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	newID, ok := m.m[key]
	return newID, ok
}

// NewIDSet returns all mapped new IDs as a boolean set.
// This is a snapshot — further Set/Get calls after this point are not reflected.
func (m *IDMap) NewIDSet() map[string]bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]bool, len(m.m)+1)
	for _, newID := range m.m {
		out[newID] = true
	}
	out[m.targetUserID] = true
	return out
}
