// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
)

// deviceFoldersMax bounds one app's report; Companion users pick folders by hand.
const deviceFoldersMax = 50

var deviceFolderID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// DeviceFolder is one folder a paired app imports from.
type DeviceFolder struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LastScanAt *int64 `json:"last_scan_at"`
}

// DeviceFoldersRequest is the body of PUT /api/device-folders.
type DeviceFoldersRequest struct {
	Folders []DeviceFolder `json:"folders"`
}

// ServerWatchedFolder is a server directory whose files are filed for the caller.
type ServerWatchedFolder struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive"`
}

// WatchedFolderDevice is one paired app and the folders it reported.
type WatchedFolderDevice struct {
	TokenID    int64          `json:"token_id"`
	Name       string         `json:"name"`
	LastUsedAt *int64         `json:"last_used_at"`
	Folders    []DeviceFolder `json:"folders"`
}

// WatchedFoldersResponse is the body of GET /api/watched-folders.
type WatchedFoldersResponse struct {
	Server  []ServerWatchedFolder `json:"server"`
	Devices []WatchedFolderDevice `json:"devices"`
}

// PutDeviceFolders serves PUT /api/device-folders. A paired app replaces the
// whole list of folders it imports from; an empty list clears it.
//
// Invariant: rows belong to the calling token, so disconnecting the app
// (token delete) removes them and signing out (token revoke) hides them.
func (s *Server) PutDeviceFolders(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsWrite) {
		return
	}
	p := auth.FromContext(r.Context())
	if p == nil || p.TokenID == 0 {
		s.writeError(w, http.StatusBadRequest, "token_required", "only a paired app can report its folders")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	var body DeviceFoldersRequest
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.Folders == nil || len(body.Folders) > deviceFoldersMax {
		s.writeError(w, http.StatusBadRequest, "bad_folders", "folders[] must list at most 50 folders")
		return
	}
	seen := make(map[string]bool, len(body.Folders))
	for _, folder := range body.Folders {
		if !deviceFolderID.MatchString(folder.ID) || seen[folder.ID] || !validDeviceFolderName(folder.Name) ||
			folder.LastScanAt != nil && *folder.LastScanAt <= 0 {
			s.writeError(w, http.StatusBadRequest, "bad_folders",
				"each folder needs a unique UUID id, a name of 1-255 characters, and a positive last_scan_at")
			return
		}
		seen[folder.ID] = true
	}

	now := time.Now().Unix()
	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if _, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM device_folders WHERE token_id = ?`, p.TokenID); err != nil {
			return err
		}
		for _, folder := range body.Folders {
			if _, err := tx.ExecContext(r.Context(), `
				INSERT INTO device_folders(token_id, folder_id, name, last_scan_at, updated_at)
				VALUES (?, ?, ?, ?, ?)`,
				p.TokenID, folder.ID, folder.Name, folder.LastScanAt, now); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errSystemUnavailable) {
		s.writeError(w, http.StatusNotFound, "system_unavailable", "system unavailable")
		return
	}
	if err != nil {
		s.serverErr(w, "device_folders.put", err)
		return
	}
	s.Log.Info("api.device_folders.put", "user_id", p.UserID, "token_id", p.TokenID, "folders", len(body.Folders))
	w.WriteHeader(http.StatusNoContent)
}

func validDeviceFolderName(name string) bool {
	return name != "" && len(name) <= 255 && utf8.ValidString(name) &&
		strings.TrimSpace(name) == name && !strings.ContainsFunc(name, unicode.IsControl)
}

// ListWatchedFolders serves GET /api/watched-folders for the web app: the
// server's watched folder and the folders each of the caller's paired apps
// reported, in the request's system.
//
// Invariant: the server folder is listed only when the caller owns it and it
// files into this system, so server paths are never shown to users whose
// archive it does not feed. Apps are the caller's own active tokens.
func (s *Server) ListWatchedFolders(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	system, err := systems.Get(r.Context(), s.DB.Read, systemID)
	if err != nil {
		s.serverErr(w, "watched_folders.system", err)
		return
	}
	response := WatchedFoldersResponse{Server: []ServerWatchedFolder{}, Devices: []WatchedFolderDevice{}}
	// A misconfigured server folder (for example, a disabled owner) must not
	// hide every user's app folders; it is omitted and logged instead.
	status, err := s.fsWatchStatus(r.Context())
	if err != nil {
		s.Log.Warn("api.watched_folders.server_status", "err", err.Error())
	} else if status.Dir != "" && status.System == system.Code &&
		p.Email != "" && strings.EqualFold(status.OwnerEmail, p.Email) {
		response.Server = append(response.Server, ServerWatchedFolder{Path: status.Dir, Recursive: status.Recursive})
	}

	rows, err := s.DB.Read.QueryContext(r.Context(), `
		SELECT t.id, t.name, t.last_used_at, f.folder_id, f.name, f.last_scan_at
		FROM device_folders f
		JOIN api_tokens t ON t.id = f.token_id
		WHERE t.user_id = ? AND t.system_id = ? AND t.revoked_at IS NULL
		ORDER BY t.created_at, t.id, f.name, f.folder_id`, p.UserID, systemID)
	if err != nil {
		s.serverErr(w, "watched_folders.devices", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var (
			tokenID    int64
			tokenName  string
			lastUsedAt sql.NullInt64
			folder     DeviceFolder
			lastScanAt sql.NullInt64
		)
		if err := rows.Scan(&tokenID, &tokenName, &lastUsedAt, &folder.ID, &folder.Name, &lastScanAt); err != nil {
			s.serverErr(w, "watched_folders.scan", err)
			return
		}
		if lastScanAt.Valid {
			folder.LastScanAt = &lastScanAt.Int64
		}
		last := len(response.Devices) - 1
		if last < 0 || response.Devices[last].TokenID != tokenID {
			device := WatchedFolderDevice{TokenID: tokenID, Name: tokenName, Folders: []DeviceFolder{}}
			if lastUsedAt.Valid {
				device.LastUsedAt = &lastUsedAt.Int64
			}
			response.Devices = append(response.Devices, device)
			last++
		}
		response.Devices[last].Folders = append(response.Devices[last].Folders, folder)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "watched_folders.rows", err)
		return
	}
	s.writeJSON(w, http.StatusOK, response)
}
