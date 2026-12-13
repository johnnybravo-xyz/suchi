// SPDX-License-Identifier: AGPL-3.0-or-later

// Object-permission grant CRUD. Owners and admins manage grants;
// receiving a grant never confers delegation rights.

package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/logx"
)

func (s *Server) ListGrants(w http.ResponseWriter, r *http.Request) {
	p := s.requireAuth(w, r)
	if p == nil {
		return
	}
	kind, id, ok := parseAclPath(w, s, r)
	if !ok {
		return
	}
	store := authz.NewStore(s.DB)
	if !s.requireGrantManager(w, r, store, p, kind, id) {
		return
	}
	grants, err := store.ListGrants(r.Context(), string(kind), id)
	if err != nil {
		s.serverErr(w, "acls.list", err)
		return
	}
	principals, err := store.ListPrincipals(r.Context())
	if err != nil {
		s.serverErr(w, "acls.principals", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"results":    grants,
		"principals": principals,
	})
}

// PutGrant — PUT /api/acls/{kind}/{id}.
// Body: {"principal_kind":"user|group", "principal_id":N, "perm_bits":N}.
// Idempotent upsert on the (object, principal) tuple.
func (s *Server) PutGrant(w http.ResponseWriter, r *http.Request) {
	p := s.requireAuth(w, r)
	if p == nil {
		return
	}
	kind, id, ok := parseAclPath(w, s, r)
	if !ok {
		return
	}
	var body struct {
		PrincipalKind string `json:"principal_kind"`
		PrincipalID   int64  `json:"principal_id"`
		PermBits      int    `json:"perm_bits"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_body", "invalid JSON")
		return
	}
	if body.PrincipalKind != "user" && body.PrincipalKind != "group" {
		s.writeError(w, http.StatusBadRequest, "bad_principal", "principal_kind must be user or group")
		return
	}
	if body.PrincipalID == 0 {
		s.writeError(w, http.StatusBadRequest, "bad_principal", "principal_id required")
		return
	}
	if err := authz.ValidatePermBits(body.PermBits); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_permissions",
			"perm_bits must be View (1), Edit (3), or Full control (7)")
		return
	}
	s.writeGrant(w, r, p, kind, id, body.PrincipalKind, body.PrincipalID, body.PermBits)
}

// DeleteGrant — DELETE /api/acls/{kind}/{id}?principal_kind=…&principal_id=…
func (s *Server) DeleteGrant(w http.ResponseWriter, r *http.Request) {
	p := s.requireAuth(w, r)
	if p == nil {
		return
	}
	kind, id, ok := parseAclPath(w, s, r)
	if !ok {
		return
	}
	pk := r.URL.Query().Get("principal_kind")
	if pk != "user" && pk != "group" {
		s.writeError(w, http.StatusBadRequest, "bad_principal", "principal_kind must be user or group")
		return
	}
	pid, err := strconv.ParseInt(r.URL.Query().Get("principal_id"), 10, 64)
	if err != nil || pid <= 0 {
		s.writeError(w, http.StatusBadRequest, "bad_principal", "principal_id must be positive")
		return
	}
	s.writeGrant(w, r, p, kind, id, pk, pid, 0)
}

func (s *Server) writeGrant(w http.ResponseWriter, r *http.Request, p *pluginapi.Principal,
	kind authz.Kind, id int64, pk string, pid int64, bits int) {
	store := authz.NewStore(s.DB)
	if !s.requireGrantManager(w, r, store, p, kind, id) {
		return
	}
	var grant *authz.Grant
	var record audit.Record
	var changed bool
	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		systemID, err := authz.ObjectSystemID(r.Context(), tx, kind, id)
		if err != nil {
			return err
		}
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		allowed, err := store.CanManageInTx(r.Context(), tx, systemPrincipal(r.Context(), current, nil), kind, id)
		if err != nil {
			return err
		}
		if !allowed {
			return errSystemUnavailable
		}
		prior, err := store.GetGrantInTx(r.Context(), tx, string(kind), id, pk, pid)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if r.Method == http.MethodDelete {
			err = store.Revoke(r.Context(), tx, string(kind), id, pk, pid)
		} else {
			grant, err = store.Grant(r.Context(), tx, current.UserID, authz.Grant{
				ObjectKind: string(kind), ObjectID: id,
				PrincipalKind: pk, PrincipalID: pid, PermBits: bits,
			})
		}
		if err != nil {
			return err
		}
		if (prior == nil && grant == nil) || (prior != nil && grant != nil && prior.PermBits == grant.PermBits) {
			return nil
		}
		// Keep access changes out of the filing-system activity feed.
		state := func(bits int) map[string]any {
			return map[string]any{"system_id": systemID, "principal_kind": pk, "principal_id": pid, "perm_bits": bits}
		}
		event := audit.Event{
			Actor: current, ObjectKind: string(kind), ObjectID: id, RequestID: logx.RequestID(r.Context()),
		}
		if prior != nil {
			event.Before = state(prior.PermBits)
		}
		if grant != nil {
			event.After = state(grant.PermBits)
		}
		switch {
		case prior == nil:
			event.Action = "acl.granted"
		case grant == nil:
			event.Action = "acl.revoked"
		default:
			event.Action = "acl.updated"
		}
		changed = true
		record, err = audit.RecordInTx(r.Context(), tx, event)
		return err
	})
	if errors.Is(err, authz.ErrPrincipalNotFound) {
		s.writeError(w, http.StatusBadRequest, "bad_principal", "principal does not exist")
		return
	} else if errors.Is(err, authz.ErrObjectNotFound) || errors.Is(err, errSystemUnavailable) || errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "object not found")
		return
	} else if err != nil {
		s.serverErr(w, "acls.write", err)
		return
	}
	if changed {
		record.Emit(r.Context(), s.Log)
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeJSON(w, http.StatusOK, grant)
}

func (s *Server) requireGrantManager(w http.ResponseWriter, r *http.Request, store *authz.Store,
	p *pluginapi.Principal, kind authz.Kind, id int64) bool {
	if !s.bindRequestSystem(w, r, p) {
		return false
	}
	allowed, err := store.CanManage(r.Context(), systemPrincipal(r.Context(), p, nil), kind, id)
	if errors.Is(err, authz.ErrObjectNotFound) || errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "object not found")
		return false
	}
	if err != nil {
		s.serverErr(w, "acls.manage", err)
		return false
	}
	if !allowed {
		s.writeError(w, http.StatusForbidden, "forbidden", "only the owner or an admin can manage access")
		return false
	}
	return true
}

// parseAclPath reads {kind}/{id} from the mux + validates kind against
// the CHECK-constraint vocabulary. Writes the error response itself
// and returns ok=false on any failure.
func parseAclPath(w http.ResponseWriter, s *Server, r *http.Request) (authz.Kind, int64, bool) {
	rawKind := r.PathValue("kind")
	kind := authz.Kind(rawKind)
	switch kind {
	case authz.KindDocument, authz.KindTag, authz.KindCorrespondent, authz.KindRenderedLayout:
		// ok
	default:
		s.writeError(w, http.StatusBadRequest, "bad_kind",
			"kind must be one of document|tag|correspondent|storage_path")
		return "", 0, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be positive")
		return "", 0, false
	}
	return kind, id, true
}
