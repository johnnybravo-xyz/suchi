// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/netutil"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

func (s *Server) visionConfig(ctx context.Context) (settings.VisionOCRConfig, error) {
	if s.ManagedVision.Model != "" {
		return s.ManagedVision, nil
	}
	return settings.LoadVisionOCR(ctx, s.DB, s.LLMAEAD)
}

func (s *Server) visionClassifier() visionocr.Options {
	if s.VisionClassifier == nil {
		return visionocr.Options{}
	}
	return s.VisionClassifier()
}

// Never follow classifier changes to a different model or destination without
// fresh image consent. Key rotations at the approved endpoint take effect live.
func visionOptions(c settings.VisionOCRConfig, classifier visionocr.Options) visionocr.Options {
	if c.Model == "" {
		return visionocr.Options{}
	}
	if _, _, err := netutil.ValidateLLMEndpoint(c.EndpointURL, c.EgressAck); err != nil {
		return visionocr.Options{}
	}
	switch c.Mode {
	case "custom":
		return visionocr.Options{Endpoint: c.EndpointURL, Model: c.Model, APIKey: c.APIKey}
	case "classifier":
		if classifier.Endpoint == c.EndpointURL && classifier.Model == c.Model {
			return classifier
		}
	}
	return visionocr.Options{}
}

// ResolveVisionOCR supplies the picker and worker with the same live provider.
func (s *Server) ResolveVisionOCR(ctx context.Context) (visionocr.Options, error) {
	c, err := s.visionConfig(ctx)
	if err != nil {
		return visionocr.Options{}, err
	}
	var classifier visionocr.Options
	if c.Mode == "classifier" {
		classifier = s.visionClassifier()
	}
	return visionOptions(c, classifier), nil
}

func (s *Server) visionSettings(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	managed := s.ManagedVision.Model != ""
	if managed && r.Method == http.MethodPatch {
		s.writeError(w, 409, "managed_setting", "Vision OCR is managed by server configuration")
		return
	}
	c, err := s.visionConfig(r.Context())
	if err != nil {
		s.serverErr(w, "settings.vision.read", err)
		return
	}
	classifier := s.visionClassifier()
	if r.Method == http.MethodPatch {
		var in struct {
			Mode     string  `json:"mode"`
			Endpoint string  `json:"endpoint_url"`
			Model    string  `json:"model"`
			Key      *string `json:"api_key"`
			Ack      bool    `json:"egress_ack"`
		}
		if err := decodeJSON(r, &in); err != nil {
			s.writeError(w, 400, "bad_json", "Invalid Vision OCR settings")
			return
		}
		next := settings.VisionOCRConfig{Mode: in.Mode}
		if in.Mode != "off" {
			next.EndpointURL, next.Model = strings.TrimSpace(in.Endpoint), strings.TrimSpace(in.Model)
			next.EgressAck = in.Ack
			if in.Mode == "custom" {
				if in.Key != nil {
					next.APIKey = strings.TrimSpace(*in.Key)
				} else if c.Mode == "custom" && c.EndpointURL == next.EndpointURL {
					next.APIKey = c.APIKey
				}
			}
			if !modelSafe.MatchString(next.Model) || visionOptions(next, classifier).Model == "" || (in.Mode != "custom" && in.Key != nil) {
				s.writeError(w, 400, "bad_vision_ocr", "Check the model, endpoint and image transfer consent")
				return
			}
		}
		if err := settings.SaveVisionOCR(r.Context(), s.DB, next, s.LLMAEAD); err != nil {
			s.serverErr(w, "settings.vision.save", err)
			return
		}
		c = next
	}
	out := map[string]any{"mode": c.Mode, "endpoint_url": c.EndpointURL, "model": c.Model, "managed": managed,
		"egress_ack": c.EgressAck, "has_key": c.APIKey != "", "active": visionOptions(c, classifier).Model != ""}
	if classifier.Model != "" {
		out["classifier"] = map[string]string{"endpoint_url": classifier.Endpoint, "model": classifier.Model}
	}
	s.writeJSON(w, 200, out)
}
