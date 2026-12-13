// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/rescan"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func TestApprovalStartReservesRescanProposals(t *testing.T) {
	s, d := workflowSystemsFixture(t)
	s.Approvals = approvals.New(d, s.Log)
	if err := s.Approvals.EnsureDef(t.Context(), 1, rescan.ProposalSlug, rescan.ProposalSpec(), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		actor *pluginapi.Principal
		slug  string
		body  string
	}{
		{adminPrincipal(1), rescan.ProposalSlug, `{}`},
		{adminPrincipal(1), rescan.ProposalSlug, `{"vars":{"kind":"ocr","current_version":2}}`},
		{memberPrincipal(5), strings.ToUpper(rescan.ProposalSlug), `{"doc_id":101,"vars":{"kind":"ocr","current_version":2}}`},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/approvals/definitions/"+tc.slug+"/start", strings.NewReader(tc.body))
		r.SetPathValue("slug", tc.slug)
		r = r.WithContext(auth.WithPrincipal(r.Context(), tc.actor))
		w := httptest.NewRecorder()
		s.ApprovalStart(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"reserved_workflow"`) {
			t.Fatalf("%s %s: status=%d body=%s", tc.actor.Role, tc.body, w.Code, w.Body.String())
		}
	}
	var runs int
	if err := d.Read.QueryRow(`SELECT COUNT(*) FROM approval_runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("reserved workflow created %d runs, err=%v", runs, err)
	}
}

func TestApprovalHandlersWithoutInstanceEngineKeepDisabledAndAuthResponses(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"register", s.ApprovalRegister}, {"start", s.ApprovalStart}, {"get run", s.ApprovalGetRun}, {"resolve", s.ApprovalResolveTask}, {"cancel", s.ApprovalCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, authenticated := range []bool{false, true} {
				ctx := context.Background()
				want := http.StatusUnauthorized
				if authenticated {
					ctx = auth.WithPrincipal(ctx, &pluginapi.Principal{UserID: 1, Role: "admin", Kind: "user"})
					want = http.StatusServiceUnavailable
				}
				r := httptest.NewRequest("POST", "/", strings.NewReader(`{}`)).WithContext(ctx)
				w := httptest.NewRecorder()
				tc.handler(w, r)
				if w.Code != want {
					t.Fatalf("authenticated=%v status=%d want=%d body=%s", authenticated, w.Code, want, w.Body.String())
				}
				if authenticated && !strings.Contains(w.Body.String(), "approvals_disabled") {
					t.Fatal(w.Body.String())
				}
			}
		})
	}
}
