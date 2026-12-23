package e2ee

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

const idleTTL = 24 * time.Hour

type Session struct {
	ID           string
	NodeID       string
	Key          []byte
	ProtoVersion int
	CreatedAt    time.Time
	LastSeenAt   time.Time
}

type Manager struct {
	mu        sync.RWMutex
	cfg       Config
	sessions  map[string]*Session
	clientIDs map[string]string
	nonces    *nonceCache
}

func NewManager(cfg Config) *Manager {
	return &Manager{
		cfg:       cfg,
		sessions:  map[string]*Session{},
		clientIDs: map[string]string{},
		nonces:    newNonceCache(defaultNonceLimit),
	}
}

// ConsumeRequestNonce records a proof nonce and reports whether it was unused.
// Callers must verify the request proof before consuming the nonce.
func (m *Manager) ConsumeRequestNonce(sessionID, nonce string) bool {
	if m == nil || m.nonces == nil {
		return false
	}
	return m.nonces.consumeAt(sessionID, nonce, time.Now())
}

func (m *Manager) consumeRequestNonceAt(sessionID, nonce string, now time.Time) bool {
	if m == nil || m.nonces == nil {
		return false
	}
	return m.nonces.consumeAt(sessionID, nonce, now)
}

func (m *Manager) Enabled() bool {
	return m != nil && m.cfg.Enabled && m.cfg.PairingSecret != ""
}

func (m *Manager) NodeID() string {
	if m == nil {
		return ""
	}
	return m.cfg.NodeID
}

func (m *Manager) PairingSecret() string {
	if m == nil {
		return ""
	}
	return m.cfg.PairingSecret
}

func (m *Manager) OpenSessionForClient(clientID string, key DerivedKey) (*Session, error) {
	return m.OpenSessionForClientWithProtocol(clientID, key, WSFrameProtocolVersion)
}

// OpenSessionForClientWithProtocol opens an E2EE session and records the
// negotiated WebSocket frame protocol version for that session.
func (m *Manager) OpenSessionForClientWithProtocol(clientID string, key DerivedKey, protoVersion int) (*Session, error) {
	if !m.Enabled() {
		return nil, errors.New("e2ee disabled")
	}
	if clientID == "" {
		return nil, errors.New("client_id required")
	}
	sessionID, err := randomSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	sess := &Session{
		ID:           sessionID,
		NodeID:       m.cfg.NodeID,
		Key:          append([]byte(nil), key.Transport...),
		ProtoVersion: NegotiateWSFrameProtocol(protoVersion),
		CreatedAt:    now,
		LastSeenAt:   now,
	}
	m.mu.Lock()
	if previousID := m.clientIDs[clientID]; previousID != "" {
		m.removeSessionLocked(previousID)
	}
	m.sessions[sess.ID] = sess
	m.clientIDs[clientID] = sess.ID
	m.mu.Unlock()
	return cloneSession(sess), nil
}

func (m *Manager) SessionForClient(clientID string) (*Session, error) {
	if !m.Enabled() {
		return nil, errors.New("e2ee_required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sessionID := m.clientIDs[clientID]
	if sessionID == "" {
		return nil, errors.New("e2ee_session_missing")
	}
	sess := m.sessions[sessionID]
	if sess == nil {
		delete(m.clientIDs, clientID)
		return nil, errors.New("e2ee_session_missing")
	}
	if expiredLocked(sess) {
		m.removeSessionLocked(sessionID)
		delete(m.clientIDs, clientID)
		return nil, errors.New("e2ee_session_expired")
	}
	sess.LastSeenAt = time.Now().UTC()
	return cloneSession(sess), nil
}

func (m *Manager) CleanupExpired() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, sess := range m.sessions {
		if expiredLocked(sess) {
			m.removeSessionLocked(id)
			m.clearClientBindingLocked(id)
		}
	}
	now := time.Now().UTC()
	if m.nonces != nil {
		m.nonces.prune(now)
	}
}

func (m *Manager) StartCleanup(stop <-chan struct{}) {
	if m == nil {
		return
	}
	ticker := time.NewTicker(time.Hour)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.CleanupExpired()
			case <-stop:
				return
			}
		}
	}()
}

func expiredLocked(sess *Session) bool {
	if sess == nil {
		return true
	}
	return time.Since(sess.LastSeenAt) > idleTTL
}

func (m *Manager) clearClientBindingLocked(sessionID string) {
	for clientID, current := range m.clientIDs {
		if current == sessionID {
			delete(m.clientIDs, clientID)
		}
	}
}

func (m *Manager) removeSessionLocked(sessionID string) {
	sess := m.sessions[sessionID]
	if sess != nil {
		zeroBytes(sess.Key)
		sess.Key = nil
	}
	delete(m.sessions, sessionID)
}

func zeroBytes(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

func cloneSession(sess *Session) *Session {
	if sess == nil {
		return nil
	}
	return &Session{
		ID:           sess.ID,
		NodeID:       sess.NodeID,
		Key:          append([]byte(nil), sess.Key...),
		ProtoVersion: sess.ProtoVersion,
		CreatedAt:    sess.CreatedAt,
		LastSeenAt:   sess.LastSeenAt,
	}
}

func randomSessionID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
