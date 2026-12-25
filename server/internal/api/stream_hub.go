package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/e2ee"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/session"

	"github.com/gorilla/websocket"
)

type wsFrameState struct {
	mu              sync.Mutex
	inbound         uint64
	outbound        uint64
	protoVersion    int
	connectionNonce string
}

type StreamHub struct {
	mu              sync.RWMutex
	e2eeManager     *e2ee.Manager
	clients         map[string]*websocket.Conn
	connLocks       map[*websocket.Conn]*sync.Mutex
	frameStates     map[*websocket.Conn]*wsFrameState
	focusedClients  map[string]bool
	sessionClients  map[string]map[string]struct{}
	pendingSessions map[string]*SessionPendingState
	backgroundTasks map[string]*sessionBackgroundState
	replayStates    map[string]*ClientReplayState
	completed       map[string]*CompletedSessionState
	edits           map[string]bool
	jobs            map[string]int
}

type PendingUserMessage struct {
	Agent       string                     `json:"agent,omitempty"`
	Model       string                     `json:"model,omitempty"`
	Mode        string                     `json:"mode,omitempty"`
	Effort      string                     `json:"effort,omitempty"`
	FastService string                     `json:"fast_service,omitempty"`
	PlanMode    bool                       `json:"plan_mode,omitempty"`
	Content     string                     `json:"content"`
	Selection   *session.ExchangeSelection `json:"selection,omitempty"`
	Timestamp   time.Time                  `json:"timestamp"`
}

type QueuedUserMessage struct {
	ID string `json:"id"`
	PendingUserMessage
	ClientCtx usecase.ClientContext `json:"-"`
}

type SessionPendingState struct {
	RootID          string
	SessionTitle    string
	Active          bool
	QueueFrozen     bool
	User            *PendingUserMessage
	Queue           []QueuedUserMessage
	ReplyingList    []StreamEvent
	BaseExchangeSeq int
	NextEventSeq    uint64
	Summary         string
	TurnStartedAt   time.Time
	UpdatedAt       time.Time
}

type ClientStreamStatus string

const (
	ClientStreamStatusReplay ClientStreamStatus = "replay"
	ClientStreamStatusLive   ClientStreamStatus = "live"
)

type ClientReplayState struct {
	Status       ClientStreamStatus
	LastEventSeq uint64
}

type CompletedSessionState struct {
	RequestID string
	Completed time.Time
}

type ReplyingSessionState struct {
	RootID       string    `json:"rootId"`
	SessionKey   string    `json:"sessionKey"`
	SessionTitle string    `json:"sessionTitle"`
	Status       string    `json:"status"`
	Summary      string    `json:"summary"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type sessionBackgroundState struct {
	RootID    string
	Tasks     []agenttypes.BackgroundTask
	UpdatedAt time.Time
}

type BackgroundTaskSessionState struct {
	RootID          string                      `json:"rootId"`
	SessionKey      string                      `json:"sessionKey"`
	BackgroundTasks []agenttypes.BackgroundTask `json:"backgroundTasks"`
	UpdatedAt       time.Time                   `json:"updatedAt"`
}

type PendingSessionSnapshot struct {
	RootID       string
	SessionTitle string
	Summary      string
	UpdatedAt    time.Time
}

type replayStep struct {
	events []StreamEvent
	live   bool
}

func blank(value string) bool {
	return strings.TrimSpace(value) == ""
}

func NewStreamHub(e2eeManager *e2ee.Manager) *StreamHub {
	return &StreamHub{
		e2eeManager:     e2eeManager,
		clients:         make(map[string]*websocket.Conn),
		connLocks:       make(map[*websocket.Conn]*sync.Mutex),
		frameStates:     make(map[*websocket.Conn]*wsFrameState),
		focusedClients:  make(map[string]bool),
		sessionClients:  make(map[string]map[string]struct{}),
		pendingSessions: make(map[string]*SessionPendingState),
		backgroundTasks: make(map[string]*sessionBackgroundState),
		replayStates:    make(map[string]*ClientReplayState),
		completed:       make(map[string]*CompletedSessionState),
	}
}

func pendingClientKey(clientID, sessionKey string) string {
	return clientID + "::" + sessionKey
}

func cloneEvent(ev StreamEvent) StreamEvent {
	return StreamEvent{Type: ev.Type, Data: ev.Data, EventCursor: ev.EventCursor}
}

func cloneUserExchange(msg *PendingUserMessage) *session.Exchange {
	if msg == nil {
		return nil
	}
	return &session.Exchange{
		Role:        "user",
		Agent:       msg.Agent,
		Model:       msg.Model,
		Mode:        msg.Mode,
		Effort:      msg.Effort,
		FastService: msg.FastService,
		Content:     msg.Content,
		Selection:   msg.Selection,
		Timestamp:   msg.Timestamp,
	}
}

func buildSessionStreamResponse(rootID, sessionKey string, event *StreamEvent) WSResponse {
	return WSResponse{
		Type: "session.stream",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": sessionKey,
			"event":       event,
		},
	}
}

func buildSessionDoneResponse(rootID, sessionKey, requestID string, replay bool, silent ...bool) WSResponse {
	payload := map[string]any{
		"root_id":     rootID,
		"session_key": sessionKey,
	}
	if replay {
		payload["replay"] = true
	}
	if len(silent) > 0 && silent[0] {
		payload["silent"] = true
	}
	return WSResponse{
		ID:      requestID,
		Type:    "session.done",
		Payload: payload,
	}
}

func buildSlashCommandStreamResponse(rootID, sessionKey, command, requestID string, event *StreamEvent) WSResponse {
	return WSResponse{
		ID:   requestID,
		Type: "session.slash_command.stream",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": sessionKey,
			"command":     command,
			"request_id":  requestID,
			"event":       event,
		},
	}
}

func buildSlashCommandDoneResponse(rootID, sessionKey, command, requestID string) WSResponse {
	return WSResponse{
		ID:   requestID,
		Type: "session.slash_command.done",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": sessionKey,
			"command":     command,
			"request_id":  requestID,
		},
	}
}

func buildSessionUserMessageResponse(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService string, planMode bool, content string, timestamp time.Time, queued bool, selection *session.ExchangeSelection) WSResponse {
	queueState := "active"
	if queued {
		queueState = "dequeued"
	}
	sessionPayload := map[string]any{
		"key":          sessionKey,
		"type":         sessionType,
		"agent":        agentName,
		"model":        model,
		"mode":         mode,
		"effort":       effort,
		"fast_service": fastService,
		"plan_mode":    planMode,
		"created_at":   timestamp,
		"updated_at":   timestamp,
	}
	if strings.TrimSpace(sessionName) != "" {
		sessionPayload["name"] = sessionName
	}
	exchangePayload := map[string]any{
		"role":         "user",
		"agent":        agentName,
		"model":        model,
		"mode":         mode,
		"effort":       effort,
		"fast_service": fastService,
		"content":      content,
		"timestamp":    timestamp,
		"queued":       queued,
		"queue_state":  queueState,
	}
	if selection != nil {
		exchangePayload["selection"] = selection
	}
	return WSResponse{
		Type: "session.user_message",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": sessionKey,
			"session":     sessionPayload,
			"exchange":    exchangePayload,
		},
	}
}

func buildSessionQueueUpdatedResponse(rootID, sessionKey string, queue []QueuedUserMessage, frozen bool) WSResponse {
	return WSResponse{
		Type: "session.queue.updated",
		Payload: map[string]any{
			"root_id":      rootID,
			"session_key":  sessionKey,
			"queue":        queue,
			"queue_frozen": frozen,
		},
	}
}

func (h *StreamHub) ensurePendingSessionLocked(sessionKey string) *SessionPendingState {
	state := h.pendingSessions[sessionKey]
	if state == nil {
		state = &SessionPendingState{}
		h.pendingSessions[sessionKey] = state
	}
	return state
}

func (h *StreamHub) clearReplayStatesForSessionLocked(sessionKey string) {
	for _, replayKey := range h.getReplayKeyListLocked(sessionKey, "") {
		delete(h.replayStates, replayKey)
	}
}

func (h *StreamHub) RegisterClient(clientID string, conn *websocket.Conn, contexts ...e2ee.WSConnectionContext) *websocket.Conn {
	if blank(clientID) || conn == nil {
		return nil
	}
	frameCtx := e2ee.WSConnectionContext{ProtoVersion: e2ee.WSFrameProtocolVersionV1}
	if len(contexts) > 0 {
		frameCtx = contexts[0]
		if frameCtx.ProtoVersion <= 0 {
			frameCtx.ProtoVersion = e2ee.WSFrameProtocolVersionV1
		}
		frameCtx.ConnectionNonce = strings.TrimSpace(frameCtx.ConnectionNonce)
	}
	h.mu.Lock()
	previous := h.clients[clientID]
	h.clients[clientID] = conn
	if _, ok := h.connLocks[conn]; !ok {
		h.connLocks[conn] = &sync.Mutex{}
	}
	if _, ok := h.frameStates[conn]; !ok {
		h.frameStates[conn] = &wsFrameState{
			protoVersion:    frameCtx.ProtoVersion,
			connectionNonce: frameCtx.ConnectionNonce,
		}
	}
	h.mu.Unlock()
	if previous == conn {
		return nil
	}
	return previous
}

func (h *StreamHub) UnregisterClient(clientID string, conn *websocket.Conn) {
	if blank(clientID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	existing := h.clients[clientID]
	delete(h.connLocks, conn)
	delete(h.frameStates, conn)
	if existing != conn {
		return
	}
	delete(h.clients, clientID)
	delete(h.focusedClients, clientID)
	for sessionKey, clientSet := range h.sessionClients {
		delete(clientSet, clientID)
		if len(clientSet) == 0 {
			delete(h.sessionClients, sessionKey)
		}
	}
	for _, replayKey := range h.getReplayKeyListLocked("", clientID) {
		delete(h.replayStates, replayKey)
	}
}

func (h *StreamHub) BindSessionClient(sessionKey, clientID string) {
	if blank(sessionKey) || blank(clientID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[clientID]; !ok {
		return
	}
	clientSet := h.sessionClients[sessionKey]
	if clientSet == nil {
		clientSet = make(map[string]struct{})
		h.sessionClients[sessionKey] = clientSet
	}
	clientSet[clientID] = struct{}{}
}

func (h *StreamHub) GetSessionClientIDs(sessionKey string, liveOnly bool) []string {
	if blank(sessionKey) {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	clientSet := h.sessionClients[sessionKey]
	if len(clientSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(clientSet))
	for clientID := range clientSet {
		if h.clients[clientID] == nil {
			continue
		}
		if liveOnly && h.isReplayClientLocked(clientID, sessionKey) {
			continue
		}
		out = append(out, clientID)
	}
	return out
}

func (h *StreamHub) getAllClientIDs() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.clients) == 0 {
		return nil
	}
	clientIDs := make([]string, 0, len(h.clients))
	for clientID, conn := range h.clients {
		if conn != nil {
			clientIDs = append(clientIDs, clientID)
		}
	}
	return clientIDs
}

// SetClientFocused records whether a connected client currently has the app in
// the foreground. Web push is suppressed while any client is focused because
// the same update is already delivered over the websocket.
func (h *StreamHub) SetClientFocused(clientID string, focused bool) {
	if h == nil || blank(clientID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if focused {
		if h.focusedClients == nil {
			h.focusedClients = make(map[string]bool)
		}
		h.focusedClients[clientID] = true
		return
	}
	delete(h.focusedClients, clientID)
}

func (h *StreamHub) HasFocusedClient() bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for clientID := range h.focusedClients {
		if h.clients[clientID] != nil {
			return true
		}
	}
	return false
}

func (h *StreamHub) SetPendingUser(rootID, sessionKey, sessionTitle, agent, model, mode, effort, fastService string, planMode bool, content string) *PendingUserMessage {
	return h.SetPendingUserAt(rootID, sessionKey, sessionTitle, agent, model, mode, effort, fastService, planMode, content, time.Now().UTC())
}

func (h *StreamHub) SetPendingUserAt(rootID, sessionKey, sessionTitle, agent, model, mode, effort, fastService string, planMode bool, content string, timestamp time.Time, baseExchangeSeq ...int) *PendingUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	} else {
		timestamp = timestamp.UTC()
	}
	state := h.ensurePendingSessionLocked(sessionKey)
	delete(h.completed, sessionKey)
	state.RootID = rootID
	state.SessionTitle = strings.TrimSpace(sessionTitle)
	state.Active = true
	state.User = &PendingUserMessage{
		Agent:       agent,
		Model:       model,
		Mode:        mode,
		Effort:      effort,
		FastService: fastService,
		PlanMode:    planMode,
		Content:     content,
		Timestamp:   timestamp,
	}
	state.ReplyingList = nil
	state.BaseExchangeSeq = 0
	if len(baseExchangeSeq) > 0 && baseExchangeSeq[0] > 0 {
		state.BaseExchangeSeq = baseExchangeSeq[0]
	}
	state.NextEventSeq = 0
	state.Summary = ""
	state.TurnStartedAt = state.User.Timestamp
	state.UpdatedAt = state.User.Timestamp
	h.clearReplayStatesForSessionLocked(sessionKey)
	return &PendingUserMessage{
		Agent:       state.User.Agent,
		Model:       state.User.Model,
		Mode:        state.User.Mode,
		Effort:      state.User.Effort,
		FastService: state.User.FastService,
		PlanMode:    state.User.PlanMode,
		Content:     state.User.Content,
		Timestamp:   state.User.Timestamp,
	}
}

// SetPendingUserSelection records the selection attached to the in-flight
// pending user message so session snapshots replayed mid-turn keep it.
func (h *StreamHub) SetPendingUserSelection(sessionKey string, selection *session.ExchangeSelection) {
	if selection == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if state := h.pendingSessions[sessionKey]; state != nil && state.User != nil {
		state.User.Selection = selection
	}
}

func (h *StreamHub) IsSessionReplying(sessionKey string) bool {
	if blank(sessionKey) {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.pendingSessions[sessionKey]
	return state != nil && state.Active
}

func cloneQueue(queue []QueuedUserMessage) []QueuedUserMessage {
	if len(queue) == 0 {
		return nil
	}
	out := make([]QueuedUserMessage, len(queue))
	copy(out, queue)
	return out
}

func (h *StreamHub) queueSnapshot(sessionKey string) (string, []QueuedUserMessage, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.pendingSessions[sessionKey]
	if state == nil {
		return "", nil, false
	}
	return state.RootID, cloneQueue(state.Queue), state.QueueFrozen
}

func (h *StreamHub) EnqueueSessionMessage(rootID, sessionKey, sessionTitle string, item QueuedUserMessage) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.enqueueSessionMessageLocked(rootID, sessionKey, sessionTitle, item)
}

// Reserve a turn before starting its goroutine so concurrent HTTP and WS
// submissions queue behind the same active conversation.
func (h *StreamHub) reserveOrQueueSessionMessage(rootID, key, title string, item QueuedUserMessage) ([]QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(key)
	if state.Active || h.edits[key] {
		if h.edits[key] {
			state.QueueFrozen = true
		}
		return h.enqueueSessionMessageLocked(rootID, key, title, item), true
	}
	delete(h.completed, key)
	now := time.Now().UTC()
	state.RootID, state.SessionTitle, state.Active = rootID, title, true
	state.TurnStartedAt = now
	state.UpdatedAt = now
	return nil, false
}

func (h *StreamHub) enqueueSessionMessageLocked(rootID, sessionKey, sessionTitle string, item QueuedUserMessage) []QueuedUserMessage {
	if item.ID == "" {
		item.ID = time.Now().UTC().Format("20060102150405.000000000")
	}
	if item.Timestamp.IsZero() {
		item.Timestamp = time.Now().UTC()
	}
	state := h.ensurePendingSessionLocked(sessionKey)
	delete(h.completed, sessionKey)
	state.RootID = rootID
	if strings.TrimSpace(sessionTitle) != "" {
		state.SessionTitle = strings.TrimSpace(sessionTitle)
	}
	state.Queue = append(state.Queue, item)
	state.UpdatedAt = item.Timestamp
	h.clearReplayStatesForSessionLocked(sessionKey)
	return cloneQueue(state.Queue)
}

func (h *StreamHub) RemoveQueuedSessionMessage(sessionKey, queueID string) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || queueID == "" {
		return nil
	}
	next := state.Queue[:0]
	for _, item := range state.Queue {
		if item.ID == queueID {
			continue
		}
		next = append(next, item)
	}
	state.Queue = next
	state.UpdatedAt = time.Now().UTC()
	h.clearReplayStatesForSessionLocked(sessionKey)
	return cloneQueue(state.Queue)
}

func (h *StreamHub) UpdateQueuedSessionMessage(sessionKey, queueID, content string) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || queueID == "" {
		return nil
	}
	for i := range state.Queue {
		if state.Queue[i].ID == queueID {
			state.Queue[i].Content = content
			break
		}
	}
	state.UpdatedAt = time.Now().UTC()
	h.clearReplayStatesForSessionLocked(sessionKey)
	return cloneQueue(state.Queue)
}

func (h *StreamHub) FreezeQueuedSessionMessages(sessionKey string) ([]QueuedUserMessage, bool) {
	if blank(sessionKey) {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || len(state.Queue) == 0 {
		return nil, false
	}
	state.QueueFrozen = true
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue), true
}

func (h *StreamHub) UnfreezeQueuedSessionMessages(sessionKey string) ([]QueuedUserMessage, bool) {
	if blank(sessionKey) {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if h.edits[sessionKey] {
		if state == nil {
			return nil, false
		}
		return cloneQueue(state.Queue), false
	}
	if state == nil || !state.QueueFrozen {
		if state == nil {
			return nil, false
		}
		return cloneQueue(state.Queue), false
	}
	state.QueueFrozen = false
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue), true
}

func (h *StreamHub) PopQueuedSessionMessage(sessionKey, queueID string) (QueuedUserMessage, []QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if h.edits[sessionKey] {
		return QueuedUserMessage{}, nil, false
	}
	if state == nil || len(state.Queue) == 0 {
		return QueuedUserMessage{}, nil, false
	}
	if state.Active {
		return QueuedUserMessage{}, cloneQueue(state.Queue), false
	}
	index := 0
	if trimmedQueueID := strings.TrimSpace(queueID); trimmedQueueID != "" {
		index = -1
		for i := range state.Queue {
			if state.Queue[i].ID == trimmedQueueID {
				index = i
				break
			}
		}
		if index < 0 {
			return QueuedUserMessage{}, cloneQueue(state.Queue), false
		}
	} else if state.QueueFrozen {
		return QueuedUserMessage{}, cloneQueue(state.Queue), false
	}
	item := state.Queue[index]
	now := time.Now().UTC()
	state.Active = true
	state.Queue = append(state.Queue[:index], state.Queue[index+1:]...)
	state.TurnStartedAt = now
	state.UpdatedAt = now
	h.clearReplayStatesForSessionLocked(sessionKey)
	return item, cloneQueue(state.Queue), true
}

func (h *StreamHub) PromoteQueuedSessionMessage(sessionKey, queueID string) ([]QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if h.edits[sessionKey] {
		return nil, false
	}
	if state == nil || len(state.Queue) == 0 {
		return nil, false
	}
	index := 0
	if trimmedQueueID := strings.TrimSpace(queueID); trimmedQueueID != "" {
		index = -1
		for i := range state.Queue {
			if state.Queue[i].ID == trimmedQueueID {
				index = i
				break
			}
		}
		if index < 0 {
			return cloneQueue(state.Queue), false
		}
	}
	if index > 0 {
		item := state.Queue[index]
		copy(state.Queue[1:index+1], state.Queue[0:index])
		state.Queue[0] = item
	}
	state.QueueFrozen = false
	state.UpdatedAt = time.Now().UTC()
	h.clearReplayStatesForSessionLocked(sessionKey)
	return cloneQueue(state.Queue), true
}

// TakeQueuedSessionMessage removes a queued message for immediate mid-turn
// steer without changing the session's active state. An empty queueID targets
// the head of the queue.
func (h *StreamHub) TakeQueuedSessionMessage(sessionKey, queueID string) (QueuedUserMessage, []QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if h.edits[sessionKey] {
		return QueuedUserMessage{}, nil, false
	}
	if state == nil || len(state.Queue) == 0 {
		return QueuedUserMessage{}, nil, false
	}
	index := 0
	if trimmedQueueID := strings.TrimSpace(queueID); trimmedQueueID != "" {
		index = -1
		for i := range state.Queue {
			if state.Queue[i].ID == trimmedQueueID {
				index = i
				break
			}
		}
		if index < 0 {
			return QueuedUserMessage{}, cloneQueue(state.Queue), false
		}
	}
	item := state.Queue[index]
	state.Queue = append(state.Queue[:index], state.Queue[index+1:]...)
	state.UpdatedAt = time.Now().UTC()
	h.clearReplayStatesForSessionLocked(sessionKey)
	return item, cloneQueue(state.Queue), true
}

// PrependQueuedSessionMessage puts a previously taken queued message back at
// the front of the queue (for example when mid-turn steer falls back or fails)
// so the message is never lost and keeps priority while preserving QueueFrozen.
func (h *StreamHub) PrependQueuedSessionMessage(rootID, sessionKey string, item QueuedUserMessage) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(sessionKey)
	delete(h.completed, sessionKey)
	if strings.TrimSpace(rootID) != "" {
		state.RootID = rootID
	}
	if item.ID == "" {
		item.ID = time.Now().UTC().Format("20060102150405.000000000")
	}
	if item.Timestamp.IsZero() {
		item.Timestamp = time.Now().UTC()
	}
	state.Queue = append([]QueuedUserMessage{item}, state.Queue...)
	state.UpdatedAt = time.Now().UTC()
	h.clearReplayStatesForSessionLocked(sessionKey)
	return cloneQueue(state.Queue)
}

func (h *StreamHub) SetPendingReply(rootID, sessionKey, sessionTitle string) {
	h.SetPendingReplyAt(rootID, sessionKey, sessionTitle, 0)
}

func (h *StreamHub) SetPendingReplyAt(rootID, sessionKey, sessionTitle string, baseExchangeSeq int) {
	if blank(sessionKey) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(sessionKey)
	wasActive := state.Active
	delete(h.completed, sessionKey)
	state.RootID = rootID
	state.SessionTitle = strings.TrimSpace(sessionTitle)
	state.Active = true
	if baseExchangeSeq > 0 {
		state.BaseExchangeSeq = baseExchangeSeq
	}
	now := time.Now().UTC()
	if !wasActive || state.TurnStartedAt.IsZero() {
		state.TurnStartedAt = now
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = now
	}
}

// EnsurePendingReply marks the session active if it is not already pending
// and reports whether it transitioned from idle to active.
func (h *StreamHub) EnsurePendingReply(rootID, sessionKey, sessionTitle string) bool {
	if h == nil || blank(sessionKey) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if existing := h.pendingSessions[sessionKey]; existing != nil && existing.Active {
		return false
	}
	state := h.ensurePendingSessionLocked(sessionKey)
	delete(h.completed, sessionKey)
	if !blank(rootID) {
		state.RootID = rootID
	}
	if trimmed := strings.TrimSpace(sessionTitle); trimmed != "" {
		state.SessionTitle = trimmed
	}
	state.Active = true
	now := time.Now().UTC()
	state.TurnStartedAt = now
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = now
	}
	return true
}

func (h *StreamHub) GetPendingUserExchange(sessionKey string) *session.Exchange {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil {
		return nil
	}
	return cloneUserExchange(state.User)
}

func (h *StreamHub) PendingSessionSnapshot(sessionKey string) PendingSessionSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.pendingSessions[sessionKey]
	if state == nil {
		return PendingSessionSnapshot{}
	}
	return PendingSessionSnapshot{
		RootID:       state.RootID,
		SessionTitle: state.SessionTitle,
		Summary:      state.Summary,
		UpdatedAt:    state.UpdatedAt,
	}
}

// pendingUserActivityAt returns the timestamp clients should use to order a
// pending session. The user message timestamp matches what the session's
// persisted updated_at becomes once the turn completes, so every device ends
// up with the same order. Runtimes without a pending user message (subagents,
// out-of-turn work) fall back to the turn start timestamp so concurrent
// streaming chunks never cause active sessions to fight for first place.
func pendingUserActivityAt(state *SessionPendingState) time.Time {
	if state == nil {
		return time.Time{}
	}
	if state.User != nil && !state.User.Timestamp.IsZero() {
		return state.User.Timestamp
	}
	if !state.TurnStartedAt.IsZero() {
		return state.TurnStartedAt
	}
	return state.UpdatedAt
}

// PendingActivityAt returns the activity timestamp of a pending session, or
// the zero time when the session has no pending state.
func (h *StreamHub) PendingActivityAt(sessionKey string) time.Time {
	if h == nil || blank(sessionKey) {
		return time.Time{}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return pendingUserActivityAt(h.pendingSessions[sessionKey])
}

// SessionPending reports whether the session currently has an in-flight reply.
// Session lists use it as the source of truth for the reply indicator.
func (h *StreamHub) SessionPending(sessionKey string) bool {
	if h == nil || blank(sessionKey) {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.pendingSessions[sessionKey]
	return state != nil && state.Active
}

func (h *StreamHub) AppendReplyEvent(sessionKey string, event StreamEvent) StreamEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(sessionKey)
	state.NextEventSeq++
	event.EventCursor = formatEventCursor(state.BaseExchangeSeq, state.NextEventSeq)
	if coalesceUserShellStreamEvent(state, event) {
		state.UpdatedAt = time.Now().UTC()
		return event
	}
	state.ReplyingList = append(state.ReplyingList, cloneEvent(event))
	state.UpdatedAt = time.Now().UTC()
	if event.Type == "message_chunk" {
		if chunk, ok := event.Data.(agenttypes.MessageChunk); ok {
			state.Summary = lastRunes(state.Summary+chunk.Content, notify.BodyMaxRunes)
		}
	} else if isAuxiliarySummaryBoundary(event.Type) {
		state.Summary = ""
	}
	return event
}

func formatEventCursor(baseExchangeSeq int, eventSeq uint64) string {
	return fmt.Sprintf("%d:%d", baseExchangeSeq, eventSeq)
}

func parseEventCursor(value string) (int, uint64, bool) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	baseExchangeSeq, err := strconv.Atoi(parts[0])
	if err != nil || baseExchangeSeq < 0 {
		return 0, 0, false
	}
	eventSeq, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return baseExchangeSeq, eventSeq, true
}

func isAuxiliarySummaryBoundary(eventType string) bool {
	switch agenttypes.EventType(eventType) {
	case agenttypes.EventTypeThoughtChunk,
		agenttypes.EventTypeToolCall,
		agenttypes.EventTypeToolUpdate,
		agenttypes.EventTypeTodoUpdate,
		agenttypes.EventTypeTaskUpdate,
		agenttypes.EventTypePlanUpdate,
		agenttypes.EventTypeCompact,
		agenttypes.EventTypeSteerUser:
		return true
	default:
		return false
	}
}

const maxReplayUserShellStreamBytes = 256 * 1024

func coalesceUserShellStreamEvent(state *SessionPendingState, event StreamEvent) bool {
	if state == nil || event.Type != string(agenttypes.EventTypeToolUpdate) {
		return false
	}
	next, ok := event.Data.(agenttypes.ToolCall)
	if !ok || next.Meta == nil || next.Meta["source"] != "userShell" || next.Meta["phase"] != "stream" || next.CallID == "" {
		return false
	}
	for i := len(state.ReplyingList) - 1; i >= 0; i-- {
		prevEvent := state.ReplyingList[i]
		if prevEvent.Type != event.Type {
			continue
		}
		prev, ok := prevEvent.Data.(agenttypes.ToolCall)
		if !ok || prev.CallID != next.CallID || prev.Meta == nil || prev.Meta["source"] != "userShell" || prev.Meta["phase"] != "stream" {
			continue
		}
		merged := prev
		merged.Status = next.Status
		merged.Meta = map[string]any{}
		for key, value := range prev.Meta {
			merged.Meta[key] = value
		}
		for key, value := range next.Meta {
			merged.Meta[key] = value
		}
		merged.Meta["replaySnapshot"] = true
		text := toolCallText(prev.Content) + toolCallText(next.Content)
		if len(text) > maxReplayUserShellStreamBytes {
			text = text[len(text)-maxReplayUserShellStreamBytes:]
			merged.Meta["replayTruncated"] = true
			merged.Meta["replayTruncation"] = "tail"
		}
		merged.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: text}}
		state.ReplyingList[i] = StreamEvent{Type: event.Type, Data: merged, EventCursor: event.EventCursor}
		return true
	}
	return false
}

func toolCallText(items []agenttypes.ToolCallContentItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	for _, item := range items {
		b.WriteString(item.Text)
	}
	return b.String()
}

func (h *StreamHub) ListReplyingSessions() []ReplyingSessionState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	items := make([]ReplyingSessionState, 0, len(h.pendingSessions))
	for sessionKey, state := range h.pendingSessions {
		if state == nil || !state.Active || blank(sessionKey) || blank(state.RootID) {
			continue
		}
		items = append(items, ReplyingSessionState{
			RootID:       state.RootID,
			SessionKey:   sessionKey,
			SessionTitle: state.SessionTitle,
			Status:       "replying",
			Summary:      state.Summary,
			UpdatedAt:    pendingUserActivityAt(state),
		})
	}
	return items
}

func (h *StreamHub) ReplayPending(rootID, clientID, sessionKey, eventCursor string) {
	h.mu.Lock()
	lastEventSeq := uint64(0)
	if state := h.pendingSessions[sessionKey]; state != nil {
		if baseExchangeSeq, parsedEventSeq, ok := parseEventCursor(eventCursor); ok &&
			baseExchangeSeq == state.BaseExchangeSeq && parsedEventSeq <= state.NextEventSeq {
			lastEventSeq = parsedEventSeq
		}
	}
	h.replayStates[pendingClientKey(clientID, sessionKey)] = &ClientReplayState{
		Status:       ClientStreamStatusReplay,
		LastEventSeq: lastEventSeq,
	}
	h.mu.Unlock()

	h.replayQueueToClient(rootID, clientID, sessionKey)
	for {
		step := h.collectReplayStep(clientID, sessionKey)
		h.replayStepToClient(rootID, clientID, sessionKey, step.events)
		if step.live {
			h.replayCompletionToClient(rootID, clientID, sessionKey)
			return
		}
	}
}

func (h *StreamHub) HasReplayClients(rootID, sessionKey string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, replayKey := range h.getReplayKeyListLocked(sessionKey, "") {
		replay := h.replayStates[replayKey]
		if replay != nil && replay.Status == ClientStreamStatusReplay {
			return true
		}
	}
	return false
}

func (h *StreamHub) ClearSessionPending(sessionKey string) {
	if blank(sessionKey) {
		return
	}
	for h.HasReplayClients("", sessionKey) {
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state != nil && len(state.Queue) > 0 {
		state.Active = false
		state.User = nil
		state.ReplyingList = nil
		state.Summary = ""
		state.TurnStartedAt = time.Time{}
		state.UpdatedAt = time.Now().UTC()
	} else {
		delete(h.pendingSessions, sessionKey)
	}
	h.clearReplayStatesForSessionLocked(sessionKey)
}

func (h *StreamHub) SendToClient(clientID string, resp WSResponse) {
	if blank(clientID) {
		return
	}
	h.mu.RLock()
	conn := h.clients[clientID]
	h.mu.RUnlock()
	if conn == nil {
		return
	}
	_ = h.WriteJSON(clientID, conn, resp)
}

func (h *StreamHub) BroadcastAll(resp WSResponse) {
	for _, clientID := range h.getAllClientIDs() {
		h.SendToClient(clientID, resp)
	}
}

func (h *StreamHub) BroadcastSessionStream(rootID, sessionKey string, event *StreamEvent) {
	if event == nil {
		return
	}
	stored := h.AppendReplyEvent(sessionKey, *event)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, true) {
		resp := buildSessionStreamResponse(rootID, sessionKey, &stored)
		h.SendToClient(clientID, resp)
	}
}

func (h *StreamHub) BroadcastSessionDone(rootID, sessionKey, requestID string) {
	h.broadcastSessionDone(rootID, sessionKey, requestID, false)
}

func (h *StreamHub) BroadcastSessionDoneSilent(rootID, sessionKey, requestID string) {
	h.broadcastSessionDone(rootID, sessionKey, requestID, true)
}

func (h *StreamHub) broadcastSessionDone(rootID, sessionKey, requestID string, silent bool) {
	h.mu.Lock()
	h.completed[sessionKey] = &CompletedSessionState{
		RequestID: requestID,
		Completed: time.Now().UTC(),
	}
	h.mu.Unlock()
	resp := buildSessionDoneResponse(rootID, sessionKey, requestID, false, silent)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, false) {
		h.SendToClient(clientID, resp)
	}
}

func (h *StreamHub) BroadcastSessionUserMessage(
	rootID string,
	sessionKey string,
	sessionType string,
	sessionName string,
	agentName string,
	model string,
	mode string,
	effort string,
	fastService string,
	planMode bool,
	content string,
	excludeClientID string,
	queued bool,
) {
	h.BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService, planMode, content, time.Now().UTC(), excludeClientID, queued, nil)
}

func (h *StreamHub) BroadcastSessionUserMessageAt(
	rootID string,
	sessionKey string,
	sessionType string,
	sessionName string,
	agentName string,
	model string,
	mode string,
	effort string,
	fastService string,
	planMode bool,
	content string,
	timestamp time.Time,
	excludeClientID string,
	queued bool,
	selection *session.ExchangeSelection,
	baseExchangeSeq ...int,
) {
	pendingUser := h.SetPendingUserAt(rootID, sessionKey, sessionName, agentName, model, mode, effort, fastService, planMode, content, timestamp, baseExchangeSeq...)
	h.SetPendingUserSelection(sessionKey, selection)
	h.BroadcastSessionPending(rootID, sessionKey, true)
	resp := buildSessionUserMessageResponse(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService, planMode, content, pendingUser.Timestamp, queued, selection)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, false) {
		if clientID == excludeClientID {
			continue
		}
		h.SendToClient(clientID, resp)
	}
}

func cloneBackgroundTasks(tasks []agenttypes.BackgroundTask) []agenttypes.BackgroundTask {
	if len(tasks) == 0 {
		return nil
	}
	out := make([]agenttypes.BackgroundTask, len(tasks))
	copy(out, tasks)
	return out
}

func backgroundTasksEqual(left, right []agenttypes.BackgroundTask) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// SetSessionBackgroundTasks replaces the live background task snapshot for a
// session and reports whether the snapshot changed.
func (h *StreamHub) SetSessionBackgroundTasks(rootID, sessionKey string, tasks []agenttypes.BackgroundTask) bool {
	if h == nil || blank(sessionKey) {
		return false
	}
	cleaned := cloneBackgroundTasks(tasks)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backgroundTasks == nil {
		h.backgroundTasks = make(map[string]*sessionBackgroundState)
	}
	existing := h.backgroundTasks[sessionKey]
	if len(cleaned) == 0 {
		if existing == nil {
			return false
		}
		delete(h.backgroundTasks, sessionKey)
		return true
	}
	if existing != nil && existing.RootID == rootID && backgroundTasksEqual(existing.Tasks, cleaned) {
		return false
	}
	h.backgroundTasks[sessionKey] = &sessionBackgroundState{
		RootID:    rootID,
		Tasks:     cleaned,
		UpdatedAt: time.Now().UTC(),
	}
	return true
}

func (h *StreamHub) ClearSessionBackgroundTasks(sessionKey string) {
	if h == nil || blank(sessionKey) {
		return
	}
	h.mu.Lock()
	delete(h.backgroundTasks, sessionKey)
	h.mu.Unlock()
}

func (h *StreamHub) SessionBackgroundTasks(sessionKey string) []agenttypes.BackgroundTask {
	if h == nil || blank(sessionKey) {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.backgroundTasks[sessionKey]
	if state == nil || len(state.Tasks) == 0 {
		return nil
	}
	return cloneBackgroundTasks(state.Tasks)
}

func (h *StreamHub) ListBackgroundTaskSessions() []BackgroundTaskSessionState {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	items := make([]BackgroundTaskSessionState, 0, len(h.backgroundTasks))
	for sessionKey, state := range h.backgroundTasks {
		if state == nil || len(state.Tasks) == 0 || blank(sessionKey) || blank(state.RootID) {
			continue
		}
		items = append(items, BackgroundTaskSessionState{
			RootID:          state.RootID,
			SessionKey:      sessionKey,
			BackgroundTasks: cloneBackgroundTasks(state.Tasks),
			UpdatedAt:       state.UpdatedAt,
		})
	}
	return items
}

// BroadcastSessionToolCallUpdated broadcasts an out-of-band tool-call state
// change (e.g. a background command that settled while the session was idle)
// without appending it to the reply stream or flipping the session pending.
func (h *StreamHub) BroadcastSessionToolCallUpdated(rootID, sessionKey string, toolCall agenttypes.ToolCall) {
	if h == nil || blank(rootID) || blank(sessionKey) {
		return
	}
	h.BroadcastAll(WSResponse{
		Type: "session.tool_call.updated",
		Payload: map[string]any{
			"root_id":     rootID,
			"session_key": sessionKey,
			"tool_call":   toolCall,
		},
	})
}

// BroadcastSessionBackgroundTasks updates and broadcasts a session's active
// background tasks (e.g. Claude local_bash) so all connected clients can
// distinguish background-running sessions from truly finished ones.
func (h *StreamHub) BroadcastSessionBackgroundTasks(rootID, sessionKey string, tasks []agenttypes.BackgroundTask) {
	if h == nil || blank(rootID) || blank(sessionKey) {
		return
	}
	if !h.SetSessionBackgroundTasks(rootID, sessionKey, tasks) {
		return
	}
	payloadTasks := cloneBackgroundTasks(tasks)
	if payloadTasks == nil {
		payloadTasks = []agenttypes.BackgroundTask{}
	}
	h.BroadcastAll(WSResponse{
		Type: "session.background_tasks.updated",
		Payload: map[string]any{
			"root_id":          rootID,
			"session_key":      sessionKey,
			"background_tasks": payloadTasks,
		},
	})
}

// BroadcastSessionPending notifies every connected client when a session
// starts or stops replying. Stream and done events only reach clients bound to
// the session, but session lists on other browsers still show the reply
// indicator, so the pending flag has to travel globally. The event also
// carries the activity timestamp so every client reorders its session list
// (active session first) without waiting for the turn to be persisted.
func (h *StreamHub) BroadcastSessionPending(rootID, sessionKey string, pending bool, updatedAt ...time.Time) {
	if h == nil || blank(rootID) || blank(sessionKey) {
		return
	}
	activityAt := time.Time{}
	if len(updatedAt) > 0 {
		activityAt = updatedAt[0]
	}
	if activityAt.IsZero() {
		h.mu.RLock()
		activityAt = pendingUserActivityAt(h.pendingSessions[sessionKey])
		h.mu.RUnlock()
	}
	payload := map[string]any{
		"root_id":     rootID,
		"session_key": sessionKey,
		"pending":     pending,
	}
	if !activityAt.IsZero() {
		payload["updated_at"] = activityAt.UTC()
	}
	h.BroadcastAll(WSResponse{
		Type:    "session.pending.updated",
		Payload: payload,
	})
}

func (h *StreamHub) BroadcastSessionQueueUpdated(rootID, sessionKey string, queue []QueuedUserMessage) {
	_, _, frozen := h.queueSnapshot(sessionKey)
	resp := buildSessionQueueUpdatedResponse(rootID, sessionKey, queue, frozen)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, false) {
		h.SendToClient(clientID, resp)
	}
}

func lastRunes(value string, max int) string {
	if max <= 0 || value == "" {
		return ""
	}
	if utf8.RuneCountInString(value) <= max {
		return value
	}
	runes := []rune(value)
	return "..." + string(runes[len(runes)-max:])
}

func (h *StreamHub) WriteJSON(clientID string, conn *websocket.Conn, value any) error {
	if conn == nil {
		return nil
	}
	lock := h.getConnLock(conn)
	lock.Lock()
	defer lock.Unlock()
	if h.e2eeManager != nil && h.e2eeManager.Enabled() {
		if resp, ok := value.(WSResponse); ok && resp.Type == "e2ee.error" {
			return conn.WriteJSON(resp)
		}
		sess, err := h.e2eeManager.SessionForClient(clientID)
		if err != nil {
			return nil
		}
		payload, err := json.Marshal(value)
		if err != nil {
			return err
		}
		state := h.frameState(conn)
		state.mu.Lock()
		sequence := state.outbound
		protoVersion := state.protoVersion
		connectionNonce := state.connectionNonce
		state.mu.Unlock()
		if protoVersion >= e2ee.WSFrameProtocolVersionV2 && connectionNonce == "" {
			return e2ee.ErrStreamInvalid
		}
		envelope, err := e2ee.EncryptBytesWithAAD(
			sess.Key,
			e2ee.WSAADForProtocol(protoVersion, e2ee.WSFrameServerToClient, connectionNonce, sequence),
			payload,
		)
		if err != nil {
			return err
		}
		state.mu.Lock()
		if state.outbound == sequence {
			state.outbound++
		}
		state.mu.Unlock()
		return conn.WriteJSON(envelope)
	}
	return conn.WriteJSON(value)
}

func (h *StreamHub) frameState(conn *websocket.Conn) *wsFrameState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.frameStates == nil {
		h.frameStates = make(map[*websocket.Conn]*wsFrameState)
	}
	state := h.frameStates[conn]
	if state == nil {
		// Unregistered connections default to the current frame protocol with
		// no connection nonce and therefore fail closed in WriteJSON and
		// DecryptWSMessage rather than downgrading to legacy framing.
		state = &wsFrameState{protoVersion: e2ee.WSFrameProtocolVersion}
		h.frameStates[conn] = state
	}
	return state
}

// DecryptWSMessage enforces the per-connection, per-direction frame sequence.
// For protocol v2 the frame AAD is also bound to the connection's random
// handshake nonce, so frames from an earlier connection fail authentication
// even after the sequence restarts at zero.
func (h *StreamHub) DecryptWSMessage(conn *websocket.Conn, key []byte, envelope *e2ee.CipherEnvelope) ([]byte, error) {
	state := h.frameState(conn)
	state.mu.Lock()
	sequence := state.inbound
	protoVersion := state.protoVersion
	connectionNonce := state.connectionNonce
	state.mu.Unlock()
	if protoVersion >= e2ee.WSFrameProtocolVersionV2 && connectionNonce == "" {
		return nil, e2ee.ErrStreamInvalid
	}
	plaintext, err := e2ee.DecryptBytesWithAAD(
		key,
		e2ee.WSAADForProtocol(protoVersion, e2ee.WSFrameClientToServer, connectionNonce, sequence),
		envelope,
	)
	if err != nil {
		return nil, err
	}
	state.mu.Lock()
	if state.inbound != sequence {
		state.mu.Unlock()
		return nil, e2ee.ErrStreamInvalid
	}
	state.inbound++
	state.mu.Unlock()
	return plaintext, nil
}

func (h *StreamHub) getConnLock(conn *websocket.Conn) *sync.Mutex {
	h.mu.RLock()
	lock := h.connLocks[conn]
	h.mu.RUnlock()
	if lock != nil {
		return lock
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if existing := h.connLocks[conn]; existing != nil {
		return existing
	}
	created := &sync.Mutex{}
	h.connLocks[conn] = created
	return created
}

func (h *StreamHub) collectReplayStep(clientID, sessionKey string) replayStep {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nextReplayStepLocked(clientID, sessionKey)
}

func (h *StreamHub) nextReplayStepLocked(clientID, sessionKey string) replayStep {
	clientKey := pendingClientKey(clientID, sessionKey)
	replay := h.replayStates[clientKey]
	if replay == nil {
		return replayStep{live: true}
	}
	state := h.pendingSessions[sessionKey]
	if state == nil {
		replay.Status = ClientStreamStatusLive
		return replayStep{live: true}
	}
	// Fold everything the subscriber missed into the current state of each
	// timeline block instead of replaying every accumulated delta. This covers
	// both cursorless subscribers (a new device opening a running session) and
	// subscribers resuming from a cursor behind the in-flight turn (for example
	// a phone reconnecting after screen-off), so the viewer catches up to the
	// latest transcript at once rather than fast-forwarding through the turn.
	events := make([]StreamEvent, 0, len(state.ReplyingList))
	maxEventSeq := replay.LastEventSeq
	for _, event := range state.ReplyingList {
		baseExchangeSeq, eventSeq, ok := parseEventCursor(event.EventCursor)
		if !ok || baseExchangeSeq != state.BaseExchangeSeq || eventSeq <= replay.LastEventSeq {
			continue
		}
		events = append(events, cloneEvent(event))
		if eventSeq > maxEventSeq {
			maxEventSeq = eventSeq
		}
	}
	if len(events) == 0 {
		replay.Status = ClientStreamStatusLive
		return replayStep{live: true}
	}
	sort.SliceStable(events, func(i, j int) bool {
		_, left, _ := parseEventCursor(events[i].EventCursor)
		_, right, _ := parseEventCursor(events[j].EventCursor)
		return left < right
	})
	events = foldReplayEvents(events)
	replay.LastEventSeq = maxEventSeq
	return replayStep{events: events}
}

// foldReplayEvents collapses the replayed deltas for an in-flight turn into
// the current state of each timeline block. Consecutive events of the same
// block are merged with the same rules the web client applies per event, so a
// subscriber catching up ends up with the same transcript as replaying every
// raw delta. A subscriber resuming from a cursor merges the folded block
// suffix into the block it already has with those same rules. Block
// boundaries, ordering, and non-timeline events (message_done,
// context_update, recovery, error) are preserved.
func foldReplayEvents(events []StreamEvent) []StreamEvent {
	out := make([]StreamEvent, 0, len(events))
	for _, event := range events {
		if n := len(out); n > 0 && foldReplayEvent(&out[n-1], event) {
			// Keep the cursor of the last folded delta so the client's cursor
			// and the replay watermark still cover every merged event.
			out[n-1].EventCursor = event.EventCursor
			continue
		}
		out = append(out, cloneEvent(event))
	}
	return out
}

func foldReplayEvent(tail *StreamEvent, next StreamEvent) bool {
	switch next.Type {
	case "message_chunk":
		prev, prevOK := tail.Data.(agenttypes.MessageChunk)
		cur, curOK := next.Data.(agenttypes.MessageChunk)
		if tail.Type != next.Type || !prevOK || !curOK {
			return false
		}
		if prev.ParentToolUseID != cur.ParentToolUseID ||
			prev.TaskID != cur.TaskID ||
			prev.SubagentType != cur.SubagentType ||
			prev.TaskDescription != cur.TaskDescription {
			return false
		}
		// Matches appendAgentChunkForSession: chunks are plain deltas.
		prev.Content += cur.Content
		tail.Data = prev
		return true
	case "thought_chunk":
		prev, prevOK := tail.Data.(agenttypes.ThoughtChunk)
		cur, curOK := next.Data.(agenttypes.ThoughtChunk)
		if tail.Type != next.Type || !prevOK || !curOK {
			return false
		}
		if prev.ParentToolUseID != cur.ParentToolUseID ||
			prev.TaskID != cur.TaskID ||
			prev.SubagentType != cur.SubagentType ||
			prev.TaskDescription != cur.TaskDescription {
			return false
		}
		if cur.ID == "" {
			// appendThoughtChunkForSession skips the cumulative-snapshot
			// heuristic when the chunk has no thought id and appends the text
			// directly to the trailing thought block.
			prev.Content += cur.Content
		} else {
			if prev.ID != cur.ID {
				return false
			}
			prev.Content = mergeThoughtChunkContent(prev.Content, cur.Content)
		}
		tail.Data = prev
		return true
	case "tool_call", "tool_call_update":
		if tail.Type != "tool_call" && tail.Type != "tool_call_update" {
			return false
		}
		prev, prevOK := tail.Data.(agenttypes.ToolCall)
		cur, curOK := next.Data.(agenttypes.ToolCall)
		if !prevOK || !curOK || prev.CallID == "" || prev.CallID != cur.CallID {
			return false
		}
		tail.Type = next.Type
		tail.Data = mergeReplayToolCall(prev, cur)
		return true
	case "todo_update":
		if tail.Type != next.Type {
			return false
		}
		// Every update replaces the last todo card in place.
		tail.Data = next.Data
		return true
	case "task_update":
		if tail.Type != next.Type {
			return false
		}
		// Every update replaces the last task-list card in place.
		tail.Data = next.Data
		return true
	case "plan_update":
		prev, prevOK := tail.Data.(agenttypes.PlanUpdate)
		cur, curOK := next.Data.(agenttypes.PlanUpdate)
		if tail.Type != next.Type || !prevOK || !curOK || prev.ID != cur.ID {
			return false
		}
		if cur.Delta {
			prev.Content += cur.Content
		} else {
			prev.Content = cur.Content
			prev.Delta = false
		}
		tail.Data = prev
		return true
	case "compact_notice":
		prev, prevOK := tail.Data.(agenttypes.CompactNotice)
		cur, curOK := next.Data.(agenttypes.CompactNotice)
		if tail.Type != next.Type || !prevOK || !curOK || prev.ID == "" || prev.ID != cur.ID {
			return false
		}
		// The client merges notices with the same id; omitted fields keep the
		// existing value.
		if cur.Status != "" {
			prev.Status = cur.Status
		}
		if cur.Summary != "" {
			prev.Summary = cur.Summary
		}
		tail.Data = prev
		return true
	case "context_update":
		if tail.Type != next.Type {
			return false
		}
		// Only the latest context window matters to the status badge.
		tail.Data = next.Data
		return true
	}
	return false
}

// mergeThoughtChunkContent mirrors the id-scoped branch of
// appendThoughtChunkForSession: a chunk that already contains the accumulated
// text is treated as a cumulative snapshot. Chunks without a thought id are
// concatenated directly instead of using this heuristic.
func mergeThoughtChunkContent(accumulated, chunk string) string {
	if chunk == "" {
		return accumulated
	}
	if accumulated == "" {
		return chunk
	}
	if strings.Contains(chunk, accumulated) {
		return chunk
	}
	if strings.Contains(accumulated, chunk) {
		return accumulated
	}
	return accumulated + chunk
}

// mergeReplayToolCall mirrors the web client's mergeToolCallForSession so the
// folded tool card has the same fields as one updated by every raw delta.
func mergeReplayToolCall(prev, cur agenttypes.ToolCall) agenttypes.ToolCall {
	merged := prev
	merged.CallID = cur.CallID
	if cur.Title != "" {
		merged.Title = cur.Title
	}
	merged.Status = cur.Status
	if cur.Kind != "" {
		merged.Kind = cur.Kind
	}
	if cur.RawType != "" {
		merged.RawType = cur.RawType
	}
	if len(cur.Locations) > 0 {
		merged.Locations = cur.Locations
	}
	if prev.Meta != nil || cur.Meta != nil {
		meta := make(map[string]any, len(prev.Meta)+len(cur.Meta))
		for key, value := range prev.Meta {
			meta[key] = value
		}
		for key, value := range cur.Meta {
			meta[key] = value
		}
		merged.Meta = meta
	}
	if isUserShellStreamToolCall(cur) {
		// The client appends userShell stream output unless the event is a
		// replay snapshot, keeping only the trailing 256 KiB.
		var content []agenttypes.ToolCallContentItem
		snapshot, _ := cur.Meta["replaySnapshot"].(bool)
		if snapshot {
			content = append([]agenttypes.ToolCallContentItem(nil), cur.Content...)
		} else {
			content = make([]agenttypes.ToolCallContentItem, 0, len(prev.Content)+len(cur.Content))
			content = append(content, prev.Content...)
			content = append(content, cur.Content...)
		}
		if text := toolCallText(content); len(text) > maxReplayUserShellStreamBytes {
			merged.Content = []agenttypes.ToolCallContentItem{{Type: "text", Text: text[len(text)-maxReplayUserShellStreamBytes:]}}
			if merged.Meta == nil {
				merged.Meta = map[string]any{}
			}
			merged.Meta["replayTruncated"] = true
			merged.Meta["replayTruncation"] = "tail"
		} else {
			merged.Content = content
		}
	} else if len(cur.Content) > 0 {
		merged.Content = cur.Content
	}
	if isTerminalToolCallStatus(prev.Status) && isRunningToolCallStatus(cur.Status) {
		merged.Status = prev.Status
	}
	return merged
}

func isUserShellStreamToolCall(call agenttypes.ToolCall) bool {
	return call.Meta != nil && call.Meta["source"] == "userShell" && call.Meta["phase"] == "stream"
}

func isTerminalToolCallStatus(status string) bool {
	switch strings.ToLower(status) {
	case "failed", "error", "complete", "success":
		return true
	}
	return false
}

func isRunningToolCallStatus(status string) bool {
	switch strings.ToLower(status) {
	case "running", "pending", "in_progress":
		return true
	}
	return false
}

func (h *StreamHub) replayStepToClient(rootID, clientID, sessionKey string, events []StreamEvent) {
	for i := range events {
		h.SendToClient(clientID, buildSessionStreamResponse(rootID, sessionKey, &events[i]))
	}
}

func (h *StreamHub) replayQueueToClient(rootID, clientID, sessionKey string) {
	stateRoot, queue, frozen := h.queueSnapshot(sessionKey)
	if rootID == "" {
		rootID = stateRoot
	}
	if rootID == "" || len(queue) == 0 {
		return
	}
	h.SendToClient(clientID, buildSessionQueueUpdatedResponse(rootID, sessionKey, queue, frozen))
}

func (h *StreamHub) replayCompletionToClient(rootID, clientID, sessionKey string) {
	if blank(rootID) || blank(clientID) || blank(sessionKey) {
		return
	}
	h.mu.Lock()
	completed := h.completed[sessionKey]
	if completed == nil {
		h.mu.Unlock()
		return
	}
	requestID := completed.RequestID
	h.mu.Unlock()
	h.SendToClient(clientID, buildSessionDoneResponse(rootID, sessionKey, requestID, true))
}

func (h *StreamHub) isReplayClientLocked(clientID, sessionKey string) bool {
	for _, replayKey := range h.getReplayKeyListLocked(sessionKey, clientID) {
		state := h.replayStates[replayKey]
		return state != nil && state.Status != ClientStreamStatusLive
	}
	return false
}

func (h *StreamHub) getReplayKeyListLocked(sessionKey, clientID string) []string {
	if len(h.replayStates) == 0 {
		return nil
	}
	keys := make([]string, 0, len(h.replayStates))
	for replayKey := range h.replayStates {
		if sessionKey != "" && !strings.HasSuffix(replayKey, "::"+sessionKey) {
			continue
		}
		if clientID != "" && !strings.HasPrefix(replayKey, clientID+"::") {
			continue
		}
		keys = append(keys, replayKey)
	}
	return keys
}
