// SPDX-License-Identifier: AGPL-3.0-or-later

package visionocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

// Alternate portrait and landscape pages so the receiver can detect repeated
// or out-of-order renders without depending on installed fonts.
func testPDF(pages int) []byte {
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	var offsets []int
	object := func(body string) {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	object("<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", i+3)
	}
	object(fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", pages, kids.String()))
	for i := range pages {
		size := "300 600"
		if i%2 != 0 {
			size = "600 300"
		}
		object("<< /Type /Page /Parent 2 0 R /Resources << >> /MediaBox [0 0 " + size + "] >>")
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Root 1 0 R /Size %d >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return pdf.Bytes()
}

func TestExtractRenderedPages(t *testing.T) {
	for _, binary := range []string{"qpdf", "pdftoppm"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s not installed", binary)
		}
	}
	const model = `local/"ocr"`
	for _, tc := range []struct {
		name   string
		pages  int
		budget int
		second string
		want   string
		calls  int32
	}{
		{"exact byte limit", 2, 6, "stop", "é\n二", 2},
		{"incomplete second page", 2, 100, "length", "", 2},
		{"separator counts towards limit", 2, 5, "stop", "", 2},
		{"too many pages before egress", maxPages + 1, 1000, "stop", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := calls.Add(1)
				if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("unexpected request target or headers")
				}
				var request struct {
					Model    string
					Messages []struct {
						Role    string
						Content []struct {
							Type, Text string
							Image      struct{ URL string } `json:"image_url"`
						}
					}
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != model || len(request.Messages) != 1 {
					t.Error("invalid chat request")
					return
				}
				msg := request.Messages[0]
				if msg.Role != "user" || len(msg.Content) != 2 || msg.Content[0].Type != "text" || msg.Content[0].Text == "" || msg.Content[1].Type != "image_url" {
					t.Error("expected instruction and one image")
					return
				}
				data, ok := strings.CutPrefix(msg.Content[1].Image.URL, "data:image/jpeg;base64,")
				img, err := jpeg.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
				if !ok || err != nil {
					t.Error("expected a complete JPEG")
					return
				}
				width, height := img.Bounds().Dx(), img.Bounds().Dy()
				if max(width, height) > maxEdge || (width < height) != (page == 1) {
					t.Errorf("unexpected page %d dimensions %dx%d", page, width, height)
				}
				text, finish := "é", "stop"
				if page == 2 {
					text, finish = "二", tc.second
				}
				fmt.Fprintf(w, `{"choices":[{"finish_reason":%q,"message":{"content":%q}}]}`, finish, text)
			}))
			defer srv.Close()
			opts := Options{Endpoint: srv.URL + "/v1/chat/completions", Model: model, APIKey: "secret"}
			got, err := Extract(t.Context(), testPDF(tc.pages), opts, tc.budget)
			if got != tc.want || (err != nil) != (tc.want == "") || calls.Load() != tc.calls {
				t.Fatalf("got %q, error %v, requests %d", got, err, calls.Load())
			}
		})
	}
}

func TestTranscribeRejectsUnsafeResponses(t *testing.T) {
	const valid = `{"choices":[{"finish_reason":"stop","message":{"content":"private"}}]}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, "private"},
		{"unsupported image", 400, "private"},
		{"invalid image input", 422, "private"},
		{"provider failure", 500, "private"},
		{"partial response", 206, valid},
		{"malformed", 200, valid + "private"},
		{"oversized", 200, valid + strings.Repeat(" ", maxResponseBytes)},
		{"refusal", 200, strings.Replace(valid, `"content"`, `"refusal":"private","content"`, 1)},
		{"empty", 200, strings.Replace(valid, "private", "  ", 1)},
		{"error envelope", 200, `{"error":"private",` + valid[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/private" || r.Header.Get("Authorization") != "" {
					t.Error("redirect followed or unexpected credentials")
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			got, err := transcribe(t.Context(), []byte("private"), Options{Endpoint: srv.URL + "/private", Model: "local"})
			if (tc.status == 400 || tc.status == 422) && (err == nil || !strings.Contains(err.Error(), "accepts images")) {
				t.Fatalf("missing model guidance: %v", err)
			}
			if got != "" || err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("unexpected result %q, %v", got, err)
			}
		})
	}
}

func TestExtractCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := Extract(ctx, nil, Options{Endpoint: "http://localhost", Model: "local"}, 100)
	if got != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %q, %v", got, err)
	}
}
