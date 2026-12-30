package session

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/metrics"
	"github.com/streamcoreai/streamcore-server/internal/plugin"
	"github.com/streamcoreai/streamcore-server/internal/rag"
)

// DefaultSessionGraceMs is how long a session with no peers is kept before the
// reaper closes it. Long enough for a client to complete an ICE restart or
// redial after a network change, short enough that an abandoned session is not
// a lasting leak.
const DefaultSessionGraceMs = 30000

// timedOutMemory is how long a session closed by its time limit is remembered,
// so the redial a client makes when its connection drops can be told apart from
// one whose session was simply lost. A client gives up redialling well inside
// this.
const timedOutMemory = 5 * time.Minute

// reapIntervalCap bounds how often the sweep runs. A short grace period should
// still not spin the sweep, and a long one should not delay a reap by minutes.
const reapIntervalCap = 10 * time.Second

type Manager struct {
	Metrics   metrics.Sink
	cfg       *config.Config
	pluginMgr *plugin.Manager
	ragClient rag.Client
	mu        sync.RWMutex
	sessions  map[string]*Session
	// resumable indexes live sessions by their current resume token, so a
	// redialling client can be reattached to the conversation it lost without
	// the session ID ever being usable as a credential.
	resumable map[string]*Session
	// usedTokens holds the IDs of single-use tokens that have opened a session,
	// each until the token itself expires. The zero time means the token has no
	// expiry and the ID is kept for the life of the process.
	usedTokens map[string]time.Time
	// timedOut holds the resume tokens of sessions closed by their time limit,
	// each until it is safe to forget. Without it a redial would be answered
	// with a new session and a new clock, and the limit would bound nothing.
	timedOut map[string]time.Time

	hooks Hooks
}

func NewManager(cfg *config.Config, pluginMgr *plugin.Manager, ragClient rag.Client) *Manager {
	return &Manager{
		cfg:        cfg,
		pluginMgr:  pluginMgr,
		ragClient:  ragClient,
		sessions:   make(map[string]*Session),
		resumable:  make(map[string]*Session),
		usedTokens: make(map[string]time.Time),
		timedOut:   make(map[string]time.Time),
	}
}

// ClaimToken records that a single-use token is opening a session. It returns
// false when the token has already opened one.
func (m *Manager) ClaimToken(id string, expires time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, used := m.usedTokens[id]; used {
		return false
	}
	m.usedTokens[id] = expires
	return true
}

// ReleaseToken undoes a claim whose session was never created, so a client
// turned away at capacity can retry with the token it has.
func (m *Manager) ReleaseToken(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.usedTokens, id)
}

// LimitSession starts the session's clock. The limit is server.max_session_ms,
// or the token's own when that is shorter or the server has none. A token can
// never lengthen the server's limit: with no api_key set, /token is open to
// anyone. Does nothing when neither side sets a limit.
func (m *Manager) LimitSession(s *Session, tokenLimit time.Duration) {
	limit := time.Duration(m.cfg.Server.MaxSessionMs) * time.Millisecond
	if tokenLimit > 0 && (limit <= 0 || tokenLimit < limit) {
		limit = tokenLimit
	}
	if limit <= 0 {
		return
	}
	s.setExpiry(limit, func() { m.expire(s, limit) })
}

// expire closes a session that has reached its time limit.
func (m *Manager) expire(s *Session, limit time.Duration) {
	m.mu.Lock()
	if m.sessions[s.ID] != s {
		// Already removed by DELETE or the reaper.
		m.mu.Unlock()
		return
	}
	delete(m.sessions, s.ID)
	if token := s.ResumeToken(); token != "" {
		delete(m.resumable, token)
		m.timedOut[token] = time.Now().Add(timedOutMemory)
	}
	m.mu.Unlock()

	log.Printf("[manager] session %s reached its %s time limit", s.ID, limit)
	s.Close()
	m.ended(s, EndTimeLimit, time.Now())
}

// TimedOut reports whether a resume token belonged to a session that was
// closed by its time limit.
func (m *Manager) TimedOut(token string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.timedOut[token]
	return ok
}

// IssueResumeToken mints a fresh resume token for a session and indexes it,
// invalidating any previous one. Returns "" when the session holds nothing a
// resume could preserve, so callers never advertise continuity the server
// cannot deliver.
//
// Rotating on every issue makes the token single-use: a stolen or logged token
// stops working the moment the legitimate client uses it, and a replay lands
// on a token the index no longer knows.
func (m *Manager) IssueResumeToken(s *Session) string {
	if s == nil || !s.Resumable() {
		return ""
	}

	old, current, err := s.rotateResumeToken()
	if err != nil {
		// Without a token the call still works; it just cannot be resumed.
		log.Printf("[manager] could not issue resume token for %s: %v", s.ID, err)
		return ""
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if old != "" {
		delete(m.resumable, old)
	}
	if m.sessions[s.ID] != s {
		// Closed while its offer was still being answered. Indexing the token
		// now would let a redial reattach to a session that is already gone.
		return ""
	}
	m.resumable[current] = s
	return current
}

// Resume looks up the session a token belongs to and detaches the token so it
// cannot be replayed. Returns nil for an unknown, already-used, or reaped
// token — the caller should then treat the request as a brand-new session.
func (m *Manager) Resume(token string) *Session {
	if token == "" {
		return nil
	}

	m.mu.Lock()
	s, ok := m.resumable[token]
	if ok {
		delete(m.resumable, token)
	}
	m.mu.Unlock()
	if !ok {
		return nil
	}

	// The connection being resumed from is gone, but its peer may still be
	// registered — it never got the chance to send DELETE. Clear it before
	// the new one arrives.
	s.evictPeers()
	return s
}

// GetOrCreate returns the named session, creating it if needed. It returns
// nil when creating would exceed server.max_sessions — checked under the same
// lock as the insert, so concurrent POSTs cannot race past the cap. An
// existing session is always returned: it holds no new capacity.
func (m *Manager) GetOrCreate(sessionID string) *Session {
	return m.GetOrCreateWith(sessionID, nil)
}

// GetOrCreateWith is GetOrCreate for a session with a setup of its own. The
// setup only shapes a session this call creates.
func (m *Manager) GetOrCreateWith(sessionID string, setup *Setup) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()

	if s, ok := m.sessions[sessionID]; ok {
		return s
	}

	if max := m.cfg.Server.MaxSessions; max > 0 && len(m.sessions) >= max {
		log.Printf("[manager] at session capacity (%d), refusing a new session", max)
		return nil
	}

	s := NewSession(sessionID, m.cfg, m.pluginMgr, m.ragClient)
	s.metrics = m.Metrics
	s.apply(setup, m.cfg, m.pluginMgr)
	m.sessions[sessionID] = s
	log.Printf("[manager] created session %s", sessionID)
	return s
}

func (m *Manager) Get(sessionID string) *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[sessionID]
}

// Count returns the number of live sessions.
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.sessions)
}

func (m *Manager) Remove(sessionID string) {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if ok {
		s.Close()
		delete(m.sessions, sessionID)
		m.dropResumeTokenLocked(s)
		log.Printf("[manager] removed session %s", sessionID)
	}
	m.mu.Unlock()
	if ok {
		m.ended(s, EndHangup, time.Now())
	}
}

// dropResumeTokenLocked un-indexes a session's resume token so a closed
// conversation can never be reattached to. Caller must hold m.mu.
func (m *Manager) dropResumeTokenLocked(s *Session) {
	if token := s.ResumeToken(); token != "" {
		delete(m.resumable, token)
	}
}

// StartReaper runs a periodic sweep that closes sessions which have had no
// peers for longer than the grace period, until ctx is cancelled.
//
// Peer teardown only reaches Session.removePeer, and DELETE is the only caller
// of Remove — so without this sweep a client that disappears mid-call (no
// DELETE, because it can't send one) leaves its Session, its context, and
// everything hanging off them alive for the life of the process.
func (m *Manager) StartReaper(ctx context.Context) {
	grace := m.grace()
	interval := grace / 3
	if interval < time.Second {
		interval = time.Second
	}
	if interval > reapIntervalCap {
		interval = reapIntervalCap
	}

	log.Printf("[manager] session reaper started (grace %s, sweep %s)", grace, interval)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.reap(now)
			}
		}
	}()
}

// reap closes every session that has been idle since before now-grace.
func (m *Manager) reap(now time.Time) {
	grace := m.grace()

	m.mu.Lock()
	var expired []*Session
	for id, s := range m.sessions {
		idle := s.IdleSince()
		if idle.IsZero() || now.Sub(idle) < grace {
			continue
		}
		expired = append(expired, s)
		delete(m.sessions, id)
		m.dropResumeTokenLocked(s)
	}
	for id, expires := range m.usedTokens {
		if !expires.IsZero() && now.After(expires) {
			delete(m.usedTokens, id)
		}
	}
	for token, forget := range m.timedOut {
		if now.After(forget) {
			delete(m.timedOut, token)
		}
	}
	m.mu.Unlock()

	// Closed outside the lock: teardown blocks on DTLS/ICE shutdown and must
	// not stall a concurrent GetOrCreate.
	for _, s := range expired {
		log.Printf("[manager] reaping idle session %s", s.ID)
		idleSince := s.IdleSince()
		s.Close()
		m.ended(s, EndIdle, idleSince)
	}
}

func (m *Manager) grace() time.Duration {
	ms := DefaultSessionGraceMs
	if m.cfg != nil && m.cfg.Server.SessionGraceMs > 0 {
		ms = m.cfg.Server.SessionGraceMs
	}
	return time.Duration(ms) * time.Millisecond
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	closed := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		s.Close()
		delete(m.sessions, id)
		closed = append(closed, s)
	}
	clear(m.resumable)
	m.mu.Unlock()
	log.Println("[manager] all sessions closed")

	now := time.Now()
	for _, s := range closed {
		m.ended(s, EndShutdown, now)
	}
}
