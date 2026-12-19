// SPDX-License-Identifier: AGPL-3.0-or-later

// /api/admin/refile — one-shot admin action that re-runs the
// document-added automations against every live doc and enqueues
// a render/move job for every live doc. See docs/refile.mdx for the
// full walkthrough.
//
// The selling point: "you can always come back to change this."
// Swap filing-tree presets, edit rendered-layout templates, tune automations,
// then hit this to make the change stick across the existing corpus.

package api

import (
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/refile"
)

// Refile — POST /api/admin/refile. Admin-only. Body is a JSON blob
// mirroring refile.Options.
func (s *Server) Refile(w http.ResponseWriter, r *http.Request) {
	p := s.requireAdmin(w, r)
	if p == nil {
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	var body struct {
		SkipAutomations bool  `json:"skip_automations,omitempty"`
		SkipRender      bool  `json:"skip_render,omitempty"`
		OwnerID         int64 `json:"owner_id,omitempty"`
	}
	// Empty body is valid — it means "run both passes across all owners".
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_body", "invalid JSON")
			return
		}
	}
	if body.OwnerID < 0 {
		s.writeError(w, http.StatusBadRequest, "bad_owner_id", "owner_id must be nonnegative")
		return
	}
	stats, err := refile.All(r.Context(), s.DB, s.Actions, s.Log, refile.Options{
		SystemID:        systemID,
		ActorID:         p.UserID,
		SkipAutomations: body.SkipAutomations,
		SkipRender:      body.SkipRender,
		OwnerID:         body.OwnerID,
	})
	if err != nil {
		s.serverErr(w, "refile.all", err)
		return
	}
	if s.Jobs != nil {
		s.Jobs.Nudge()
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"docs_scanned":        stats.DocsScanned,
		"automations_applied": stats.AutomationsApplied,
		"render_enqueued":     stats.RenderEnqueued,
		"errors":              stats.Errors,
		"elapsed_ms":          stats.Elapsed.Milliseconds(),
	})
}
