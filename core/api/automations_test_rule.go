// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/automations"
)

// TestAutomation previews trigger matches without saving or running a rule.
func (s *Server) TestAutomation(w http.ResponseWriter, r *http.Request) {
	systemID, ok := s.automationDraftSystem(w, r)
	if !ok || !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	var body struct {
		Triggers []automations.Trigger `json:"triggers"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Triggers == nil {
		s.writeError(w, http.StatusBadRequest, "bad_body", "expected a JSON object with a triggers array")
		return
	}
	where, args, ok := s.documentListWhere(w, r, documentScope{}, false)
	if !ok {
		return
	}
	result, err := automations.New(s.DB, s.Actions).Preview(r.Context(), systemID, body.Triggers, where, args)
	if err != nil {
		var invalid *automations.TriggerError
		if errors.As(err, &invalid) {
			s.writeError(w, http.StatusBadRequest, "invalid_triggers", invalid.Error())
			return
		}
		s.serverErr(w, "automations.test", err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}
