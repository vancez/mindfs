package api

import (
	"net/http"
	"strings"
)

func (h *HTTPHandler) handleAntigravityQuotaGet(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.AppContext == nil || h.AppContext.GetAgentPool() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent pool not configured"))
		return
	}
	agentName := strings.TrimSpace(r.URL.Query().Get("agent"))
	if agentName == "" {
		agentName = "antigravity"
	}
	forceRefresh := truthyQuery(r, "refresh")
	status, err := h.AppContext.GetAgentPool().AntigravityQuota(r.Context(), agentName, forceRefresh)
	if err != nil {
		respondError(w, http.StatusBadGateway, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, status)
}
