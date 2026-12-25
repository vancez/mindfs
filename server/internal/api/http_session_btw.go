package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/apperr"
	"mindfs/server/internal/session"
)

func (h *HTTPHandler) handleSessionBTWCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RootID           string             `json:"root_id"`
		SessionKey       string             `json:"session_key"`
		ParentSessionKey string             `json:"parent_session_key"`
		Question         string             `json:"question"`
		AnchorSeq        int                `json:"anchor_seq"`
		Seq              int                `json:"seq"`
		Quote            string             `json:"quote"`
		Selection        *usecase.Selection `json:"selection"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := decoder.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondError(w, http.StatusBadRequest, errInvalidRequest("one JSON object required"))
		return
	}
	rootID := strings.TrimSpace(req.RootID)
	parentKey := strings.TrimSpace(req.SessionKey)
	if parentKey == "" {
		parentKey = strings.TrimSpace(req.ParentSessionKey)
	}
	question := strings.TrimSpace(req.Question)
	anchorSeq := req.AnchorSeq
	if anchorSeq <= 0 {
		anchorSeq = req.Seq
	}
	if rootID == "" || parentKey == "" || question == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id, session_key and question are required"))
		return
	}

	out, err := h.service().CreateBTWSession(r.Context(), usecase.CreateBTWSessionInput{
		RootID:           rootID,
		ParentSessionKey: parentKey,
		Question:         question,
		AnchorSeq:        anchorSeq,
		Quote:            req.Quote,
	})
	if err != nil {
		log.Printf("[session/btw] create.failed root=%s parent=%s anchor_seq=%d err=%v", rootID, parentKey, anchorSeq, err)
		respondError(w, btwHTTPStatusForError(err), err)
		return
	}

	if h.AppContext != nil && out.Session != nil {
		h.AppContext.GetSessionStreamHub().BroadcastAll(WSResponse{
			Type: "session.created",
			Payload: map[string]any{
				"root_id": rootID,
				"session": h.sessionListResponse(out.Session),
			},
		})
	}

	now := time.Now().UTC()
	requestID := "btw-" + now.Format("20060102150405.000000000")
	clientCtx := usecase.ClientContext{
		CurrentRoot: rootID,
		Selection:   req.Selection,
	}
	ws := &WSHandler{AppContext: h.AppContext}
	ws.submitSessionMessage(sessionMessageJob{
		RootID:          rootID,
		RuntimeRootPath: out.RuntimeRootPath,
		Key:             out.Session.Key,
		RequestID:       requestID,
		SessionType:     out.Session.Type,
		SessionName:     out.Session.Name,
		ClientCtx:       clientCtx,
		User: PendingUserMessage{
			Agent:       out.Agent,
			Model:       out.Model,
			Mode:        out.Mode,
			Effort:      out.Effort,
			FastService: out.FastService,
			PlanMode:    out.PlanMode,
			Content:     question,
			Selection:   usecase.ExchangeSelectionFrom(req.Selection),
			Timestamp:   now,
		},
	})

	var pendingUser *session.Exchange
	if h.AppContext != nil {
		pendingUser = h.AppContext.GetSessionStreamHub().GetPendingUserExchange(out.Session.Key)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"root_id":            rootID,
		"parent_session_key": parentKey,
		"session_key":        out.Session.Key,
		"request_id":         requestID,
		"anchor":             out.Source.Anchor,
		"session":            h.sessionResponse(out.Session, pendingUser, agenttypes.ContextWindow{}, nil),
	})
}

func (h *HTTPHandler) handleSessionBTWList(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	parentKey := strings.TrimSpace(chi.URLParam(r, "key"))
	if parentKey == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session key required"))
		return
	}
	beforeTime, err := parseOptionalTimeQuery(r, "before_time")
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parsePositiveIntQuery(r, "limit")
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("limit must be a positive integer"))
		return
	}
	if limit <= 0 {
		limit = childSessionPageSize
	} else if limit > childSessionMaxLimit {
		limit = childSessionMaxLimit
	}
	out, err := h.service().ListBTWSessions(r.Context(), usecase.ListBTWSessionsInput{
		RootID:           rootID,
		ParentSessionKey: parentKey,
		BeforeTime:       beforeTime,
		Limit:            limit,
	})
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err)
		return
	}
	items := make([]map[string]any, 0, len(out.Items))
	for _, item := range out.Items {
		items = append(items, map[string]any{
			"session":        h.sessionListResponse(item.Session),
			"btw":            item.Source,
			"pending":        h.sessionPending(item.Session),
			"exchange_count": item.ExchangeCount,
			"last_question":  item.LastQuestion,
			"last_answer":    item.LastAnswer,
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"root_id":            rootID,
		"parent_session_key": parentKey,
		"items":              items,
	})
}

func (h *HTTPHandler) handleSessionBTWQA(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	if key == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session key required"))
		return
	}
	forMergeRaw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("for_merge")))
	forMerge := forMergeRaw == "1" || forMergeRaw == "true"

	out, err := h.service().GetBTWQA(r.Context(), usecase.GetBTWQAInput{
		RootID:      rootID,
		Key:         key,
		RequireIdle: forMerge,
	})
	if err != nil {
		respondError(w, btwHTTPStatusForError(err), err)
		return
	}
	pending := h.sessionPending(out.Session)
	if forMerge && pending {
		respondError(w, http.StatusConflict, usecase.ErrBTWBusy)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"root_id":            rootID,
		"session_key":        out.Session.Key,
		"parent_session_key": out.ParentSessionKey,
		"pending":            pending,
		"anchor":             out.Source.Anchor,
		"btw":                out.Source,
		"pairs":              out.Pairs,
		"exchanges":          out.Session.Exchanges,
		"merge_text":         out.MergeText,
	})
}

func btwHTTPStatusForError(err error) int {
	switch {
	case errors.Is(err, usecase.ErrBTWUnsupported):
		return http.StatusNotImplemented
	case errors.Is(err, usecase.ErrBTWBusy), errors.Is(err, usecase.ErrBTWNoCompletedTurn):
		return http.StatusConflict
	case errors.Is(err, usecase.ErrNotBTWSession):
		return http.StatusBadRequest
	case strings.Contains(strings.ToLower(err.Error()), "not found"):
		return http.StatusNotFound
	default:
		return http.StatusBadRequest
	}
}

func btwWSErrorCode(err error) string {
	if appErr, ok := apperr.Classify(err); ok && strings.TrimSpace(appErr.Code) != "" {
		return appErr.Code
	}
	return "session.btw_create_failed"
}

func (h *WSHandler) handleSessionBTWCreate(ctx context.Context, conn *websocket.Conn, clientID string, req WSRequest) {
	rootID := getString(req.Payload, "root_id")
	parentKey := getString(req.Payload, "session_key")
	if parentKey == "" {
		parentKey = getString(req.Payload, "parent_session_key")
	}
	question := strings.TrimSpace(getString(req.Payload, "question"))
	anchorSeq := getInt(req.Payload, "anchor_seq")
	if anchorSeq <= 0 {
		anchorSeq = getInt(req.Payload, "seq")
	}
	quote := getString(req.Payload, "quote")
	if rootID == "" || parentKey == "" || question == "" {
		h.sendWSError(conn, clientID, req.ID, "invalid_request", "root_id, session_key and question required")
		return
	}

	reservation, reserved := h.reserveRequest(clientID, req)
	userTimestamp := reservation.at
	if !reserved {
		if reservation.done != nil {
			select {
			case <-reservation.done:
			case <-ctx.Done():
				return
			}
		}
		if cached, ok := h.cachedRequestResponse(reservation); ok {
			_ = h.writeWSJSON(clientID, conn, cached)
			return
		}
		h.sendWSError(conn, clientID, req.ID, "session.btw_create_failed", "duplicate btw request did not complete; please retry")
		return
	}
	requestSucceeded := false
	defer func() {
		if !requestSucceeded {
			h.releaseRequest(reservation)
		}
	}()

	uc := &usecase.Service{Registry: h.AppContext}
	out, err := uc.CreateBTWSession(ctx, usecase.CreateBTWSessionInput{
		RootID:           rootID,
		ParentSessionKey: parentKey,
		Question:         question,
		AnchorSeq:        anchorSeq,
		Quote:            quote,
	})
	if err != nil {
		h.sendWSError(conn, clientID, req.ID, btwWSErrorCode(err), err.Error())
		return
	}

	streamHub := h.AppContext.GetSessionStreamHub()
	httpHelper := &HTTPHandler{AppContext: h.AppContext}
	streamHub.BroadcastAll(WSResponse{
		Type: "session.created",
		Payload: map[string]any{
			"root_id": rootID,
			"session": httpHelper.sessionListResponse(out.Session),
		},
	})
	streamHub.BindSessionClient(out.Session.Key, clientID)

	requestID := strings.TrimSpace(req.ID)
	if requestID == "" {
		requestID = "btw-" + userTimestamp.Format("20060102150405.000000000")
	}
	clientCtx := parseClientContext(req.Payload, rootID)
	if clientCtx.Selection == nil {
		if rawSel, ok := req.Payload["selection"]; ok && rawSel != nil {
			if body, err := json.Marshal(rawSel); err == nil {
				var sel usecase.Selection
				if err := json.Unmarshal(body, &sel); err == nil {
					clientCtx.Selection = &sel
				}
			}
		}
	}
	h.submitSessionMessage(sessionMessageJob{
		RootID:          rootID,
		RuntimeRootPath: out.RuntimeRootPath,
		Key:             out.Session.Key,
		RequestID:       requestID,
		SessionType:     out.Session.Type,
		SessionName:     out.Session.Name,
		ClientCtx:       clientCtx,
		User: PendingUserMessage{
			Agent:       out.Agent,
			Model:       out.Model,
			Mode:        out.Mode,
			Effort:      out.Effort,
			FastService: out.FastService,
			PlanMode:    out.PlanMode,
			Content:     question,
			Selection:   usecase.ExchangeSelectionFrom(clientCtx.Selection),
			Timestamp:   userTimestamp,
		},
	})

	createdResp := WSResponse{
		ID:   req.ID,
		Type: "session.btw.created",
		Payload: map[string]any{
			"root_id":            rootID,
			"parent_session_key": parentKey,
			"session_key":        out.Session.Key,
			"request_id":         requestID,
			"anchor":             out.Source.Anchor,
			"session":            httpHelper.sessionListResponse(out.Session),
		},
	}
	h.completeRequestResponse(reservation, createdResp)
	_ = h.writeWSJSON(clientID, conn, createdResp)
	requestSucceeded = true
}

func sessionDisplaySettings(s *session.Session) (mode, effort, fastService string) {
	if s == nil {
		return "", "", ""
	}
	mode = session.InferModeFromSession(s)
	effort = session.InferEffortFromSession(s)
	fastService = session.InferFastServiceFromSession(s)
	if len(s.Exchanges) == 0 {
		if btwSrc, ok := usecase.ParseAnyBTWSource(s.Source); ok {
			if mode == "" {
				mode = strings.TrimSpace(btwSrc.Mode)
			}
			if effort == "" {
				effort = strings.TrimSpace(btwSrc.Effort)
			}
			if fastService == "" {
				fastService = strings.TrimSpace(btwSrc.FastService)
			}
		}
	}
	return mode, effort, fastService
}
