// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/netutil"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

type visionStatus struct {
	Model        string `json:"model"`
	Target       string `json:"target"`
	Hosted       bool   `json:"hosted"`
	Enabled      bool   `json:"enabled"`
	AutoEmpty    bool   `json:"auto_empty"`
	Subscription bool   `json:"subscription"`
}

func (s *Server) visionModel() (visionocr.Options, visionStatus) {
	if s.demo.Enabled || s.ActiveVisionModel == nil {
		return visionocr.Options{}, visionStatus{}
	}
	model, subscription := s.ActiveVisionModel()
	status := visionStatus{Model: model.Model, Subscription: subscription}
	if !subscription && model.Endpoint != "" && model.Model != "" {
		status.Target = model.Target()
	}
	return model, status
}

// ResolveVisionOCR supplies the picker and worker with the same live provider.
func (s *Server) ResolveVisionOCR(ctx context.Context) (visionocr.Options, error) {
	model, status := s.visionModel()
	if status.Target == "" {
		return visionocr.Options{}, nil
	}
	cfg, err := settings.LoadVisionOCR(ctx, s.DB)
	if err != nil || cfg.Target != status.Target {
		return visionocr.Options{}, err
	}
	model.AutoEmpty = cfg.AutoEmpty
	return model, nil
}

func (s *Server) visionSettings(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if s.demo.Enabled {
		s.writeError(w, http.StatusForbidden, "demo_restricted", "Vision OCR is unavailable in demo mode")
		return
	}
	var in struct {
		Target    string `json:"target"`
		Enabled   *bool  `json:"enabled"`
		AutoEmpty bool   `json:"auto_empty"`
	}
	if r.Method == http.MethodPatch {
		if err := decodeJSON(r, &in); err != nil || in.Enabled == nil {
			s.writeError(w, 400, "bad_json", "Invalid Vision OCR settings")
			return
		}
		s.modelMu.Lock()
		defer s.modelMu.Unlock()
	}
	model, status := s.visionModel()
	if status.Target != "" {
		_, local, _ := netutil.ValidateLLMEndpoint(model.Endpoint, true)
		status.Hosted = !local
	}
	var cfg settings.VisionOCRConfig
	if in.Enabled != nil {
		if in.Target != status.Target || (*in.Enabled && status.Target == "") {
			s.writeError(w, 400, "bad_vision_ocr", "Choose the current AI model again")
			return
		}
		if *in.Enabled {
			cfg = settings.VisionOCRConfig{Target: in.Target, AutoEmpty: in.AutoEmpty}
		}
		if err := settings.SaveVisionOCR(r.Context(), s.DB, cfg); err != nil {
			s.serverErr(w, "settings.vision.save", err)
			return
		}
	} else {
		var err error
		cfg, err = settings.LoadVisionOCR(r.Context(), s.DB)
		if err != nil {
			s.serverErr(w, "settings.vision.read", err)
			return
		}
	}
	status.Enabled = status.Target != "" && status.Target == cfg.Target
	status.AutoEmpty = status.Enabled && cfg.AutoEmpty
	s.writeJSON(w, 200, status)
}
