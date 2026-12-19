// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Handler tests for /api/stats/. Covers:
//   - anonymous → 401
//   - admin sees the full population; counts match live + trashed + inbox
//   - member ACL-scoped: counts drop to only-visible docs
//   - member sees pending_approvals for their own assignee
//   - dead_jobs admin-only (member gets 0)
//   - mailbox errors system-, capability-, owner-, and enabled-scoped
//   - inbox_category_id emitted; 7d ingested trend correct

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/db"
)

func newStatsServer(t *testing.T) *Server {
	t.Helper()
	d := openTestDB(t)
	seedUser(t, d, 1)
	return &Server{DB: d, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
}

func seedStatsJDInbox(t *testing.T, d *db.DB) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := d.Write.ExecContext(ctx, `
		INSERT OR IGNORE INTO jd_areas(system_id, code_start, code_end, name, position)
		VALUES (1, 0, 9, 'Test', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write.ExecContext(ctx, `
		INSERT OR IGNORE INTO jd_categories(system_id, id, area_start, code, name, system)
		VALUES (1, 1, 0, 1, 'Inbox', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write.ExecContext(ctx, `
		UPDATE jd_systems SET inbox_category_id=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	return 1
}

func seedStatsDoc(t *testing.T, d *db.DB, ownerID int64, sha, title string, jdCat int64, trashed bool, createdAt int64) int64 {
	t.Helper()
	seedUser(t, d, ownerID)
	var trashCol any
	if trashed {
		trashCol = createdAt
	}
	res, err := d.Write.ExecContext(context.Background(), `
		INSERT INTO documents(system_id, owner_id, original_blob, original_size, title, jd_category_id, trashed_at, created_at, updated_at)
		VALUES (1, ?, ?, 0, ?, ?, ?, ?, ?)
	`, ownerID, sha, title, jdCat, trashCol, createdAt, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func doStats(t *testing.T, s *Server, principal *pluginapi.Principal) (int, StatsResponse) {
	t.Helper()
	return doStatsPath(t, s, "/api/stats/", principal)
}

func doStatsPath(t *testing.T, s *Server, path string, principal *pluginapi.Principal) (int, StatsResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx := context.Background()
	if principal != nil {
		ctx = auth.WithPrincipal(ctx, principal)
	}
	r := httptest.NewRequest("GET", path, nil).WithContext(ctx)
	s.GetStats(rec, r)
	var body StatsResponse
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("json: %v; body=%s", err, rec.Body.String())
		}
	}
	return rec.Code, body
}

func TestStats_Unauthenticated(t *testing.T) {
	s := newStatsServer(t)
	code, _ := doStats(t, s, nil)
	if code != 401 {
		t.Fatalf("anonymous status=%d, want 401", code)
	}
}

func TestStats_DemoAnonymousNeedsNoUserRow(t *testing.T) {
	s := newStatsServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	seedStatsDoc(t, s.DB, 1, "demo:public", "Corpus", inbox, false, time.Now().Unix())
	seedStatsDoc(t, s.DB, 2, "private-scratch", "Private upload", inbox, false, time.Now().Unix())
	if _, err := s.DB.ExecWrite(t.Context(), `UPDATE users SET email='corpus@demo.suchi.page' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	code, body := doStats(t, s, &pluginapi.Principal{Kind: PrincipalKindDemoAnon, Role: "member"})
	if code != 200 || body.DocumentsTotal != 1 || body.PendingIntelligence != 0 {
		t.Fatalf("demo stats status=%d body=%+v", code, body)
	}
}

func TestStats_AdminSeesEverything(t *testing.T) {
	s := newStatsServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	now := time.Now().Unix()
	// Four live Inbox documents, one older than the seven-day window.
	seedStatsDoc(t, s.DB, 1, "sha_a", "a", inbox, false, now)
	seedStatsDoc(t, s.DB, 1, "sha_b", "b", inbox, false, now)
	seedStatsDoc(t, s.DB, 1, "sha_c", "c", inbox, false, now)
	seedStatsDoc(t, s.DB, 1, "sha_d", "d", inbox, true, now)
	seedStatsDoc(t, s.DB, 1, "sha_e", "e", inbox, false, now-int64(30*24*time.Hour/time.Second))

	code, body := doStats(t, s, adminPrincipal(1))
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if body.DocumentsTotal != 4 {
		t.Errorf("docs total = %d, want 4", body.DocumentsTotal)
	}
	if body.TrashCount != 1 {
		t.Errorf("trash count = %d, want 1", body.TrashCount)
	}
	if body.InboxCount != 4 {
		t.Errorf("inbox count = %d, want 4", body.InboxCount)
	}
	if body.InboxCategoryID != inbox {
		t.Errorf("inbox_category_id = %d, want %d", body.InboxCategoryID, inbox)
	}
	if body.Ingested7d != 3 {
		t.Errorf("ingested_7d = %d, want 3", body.Ingested7d)
	}
}

func TestStats_CountsNewestVisibleVersionsWithoutHidingJobs(t *testing.T) {
	s := newStatsServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	now := time.Now().Unix()
	older := seedStatsDoc(t, s.DB, 2, "older", "Original", inbox, false, now)
	seedStatsDoc(t, s.DB, 1, "newer", "Update", inbox, false, now)
	seedStatsDoc(t, s.DB, 1, "trashed", "Discarded", inbox, true, now)
	if _, err := s.DB.ExecWrite(t.Context(), `
		UPDATE documents SET version_family_key='v:22222222222222222222222222222222';
		INSERT INTO jobs(system_id, doc_id, kind, next_run_at, created_at, updated_at)
		VALUES (1, ?, 'post-ingest', 0, 0, 0)`, older); err != nil {
		t.Fatal(err)
	}
	seedStatsDoc(t, s.DB, 1, "future", "Future timestamp", inbox, false, now+86400)
	for _, actor := range []*pluginapi.Principal{adminPrincipal(1), memberPrincipal(2)} {
		status, stats := doStats(t, s, actor)
		_, _, count := doList(t, s, "/api/documents/", actor)
		if status != 200 || stats.DocumentsTotal != int64(count) || stats.InboxCount != int64(count) ||
			stats.Ingested7d != 1 || stats.ProcessingReading != 1 {
			t.Fatalf("%s: status=%d list=%d stats=%+v", actor.Role, status, count, stats)
		}
		if actor.Role == "admin" && stats.TrashCount != 1 {
			t.Fatalf("trashed version missing: %+v", stats)
		}
	}
}

func TestStats_MemberScopedByOwner(t *testing.T) {
	s := newStatsServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	now := time.Now().Unix()

	// Doc owned by user 1, doc owned by user 2. User 2 (member)
	// must only see the doc they own.
	seedStatsDoc(t, s.DB, 1, "sha_owner1", "user1", inbox, false, now)
	seedStatsDoc(t, s.DB, 2, "sha_owner2", "user2", inbox, false, now)
	seedStatsDoc(t, s.DB, 2, "own-trash", "Mine", inbox, true, now)
	shared := seedStatsDoc(t, s.DB, 1, "shared-trash", "Shared", inbox, true, now)
	if _, err := s.DB.ExecWrite(t.Context(), `
		INSERT INTO object_acls(object_kind,object_id,principal_kind,principal_id,perm_bits,created_at)
		VALUES ('document',?,'user',2,7,0)`, shared); err != nil {
		t.Fatal(err)
	}

	code, body := doStats(t, s, memberPrincipal(2))
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if body.DocumentsTotal != 1 {
		t.Errorf("member docs total = %d, want 1 (ACL scoped)", body.DocumentsTotal)
	}
	if body.InboxCount != 1 {
		t.Errorf("member inbox = %d, want 1", body.InboxCount)
	}
	if body.TrashCount != 1 {
		t.Errorf("member Trash count = %d, want only the member's own document", body.TrashCount)
	}
	// Members must not see dead-job count even if there are dead
	// jobs; this test doesn't seed any, but the code path is
	// short-circuited by role so 0 is correct.
	if body.DeadJobs != 0 {
		t.Errorf("member dead_jobs = %d, want 0", body.DeadJobs)
	}
}

func TestStats_MailboxErrorsScopedToManagers(t *testing.T) {
	s := newStatsServer(t)
	seedMember(t, s, 2, `["mailboxes"]`)
	seedMember(t, s, 3, `[]`)
	if _, err := s.DB.Write.ExecContext(t.Context(), `
		UPDATE jd_systems SET code = 'S01' WHERE id = 1;
		INSERT INTO jd_systems(id, code, name, taxonomy, created_at, updated_at)
		VALUES (2, 'S02', 'Second', 'jd', 0, 0);
		INSERT OR IGNORE INTO jd_system_members(system_id, user_id, created_at)
		VALUES (1, 2, 0), (1, 3, 0);
		INSERT INTO email_accounts(
			system_id, name, owner_id, provider, host, port, use_tls,
			auth_method, username, sealed_secret, enabled, last_error, created_at, updated_at
		) VALUES
			(1, 'admin-error', 1, 'custom', 'mail', 993, 1, 'password', 'a', x'01', 1, 'Login failed: admin', 0, 0),
			(1, 'member-error', 2, 'custom', 'mail', 993, 1, 'password', 'b', x'01', 1, 'Connect failed: member', 0, 0),
			(1, 'hidden-owner-error', 3, 'custom', 'mail', 993, 1, 'password', 'c', x'01', 1, 'fetch failed', 0, 0),
			(1, 'disabled-error', 1, 'custom', 'mail', 993, 1, 'password', 'd', x'01', 0, 'Login failed: disabled', 0, 0),
			(1, 'healthy', 1, 'custom', 'mail', 993, 1, 'password', 'e', x'01', 1, NULL, 0, 0),
			(2, 'other-system-error', 1, 'custom', 'mail', 993, 1, 'password', 'f', x'01', 1, 'Login failed: foreign', 0, 0)
	`); err != nil {
		t.Fatal(err)
	}

	code, admin := doStatsPath(t, s, "/api/stats/?system=S01", adminPrincipal(1))
	if code != 200 || admin.MailboxErrors != 3 {
		t.Fatalf("admin mailbox errors: status=%d count=%d, want 200/3", code, admin.MailboxErrors)
	}
	code, member := doStatsPath(t, s, "/api/stats/?system=S01", memberPrincipal(2))
	if code != 200 || member.MailboxErrors != 1 {
		t.Fatalf("capable member mailbox errors: status=%d count=%d, want 200/1", code, member.MailboxErrors)
	}
	code, member = doStatsPath(t, s, "/api/stats/?system=S01", memberPrincipal(3))
	if code != 200 || member.MailboxErrors != 0 {
		t.Fatalf("member without capability: status=%d count=%d, want 200/0", code, member.MailboxErrors)
	}
	code, admin = doStatsPath(t, s, "/api/stats/?system=S02", adminPrincipal(1))
	if code != 200 || admin.MailboxErrors != 1 {
		t.Fatalf("other system mailbox errors: status=%d count=%d, want 200/1", code, admin.MailboxErrors)
	}
}

func TestStats_DeadJobsAdminOnly(t *testing.T) {
	s := newStatsServer(t)
	seedUser(t, s.DB, 1)
	seedUser(t, s.DB, 2)
	// One selected-system dead job and one running job; global jobs stay out.
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		UPDATE users SET role = 'member' WHERE id = 2;
		INSERT INTO jobs(system_id, kind, state, next_run_at, created_at, updated_at)
		VALUES (1, 'post-ingest', 'dead', 0, 0, 0),
		       (1, 'post-ingest', 'running', 0, 0, 0),
		       (NULL, 'maintenance', 'dead', 0, 0, 0)
	`); err != nil {
		t.Fatal(err)
	}

	code, admin := doStats(t, s, adminPrincipal(1))
	if code != 200 || admin.DeadJobs != 1 {
		t.Errorf("admin stats: status=%d dead_jobs=%d, want 200/1", code, admin.DeadJobs)
	}

	code, member := doStats(t, s, memberPrincipal(2))
	if code != 200 || member.DeadJobs != 0 {
		t.Errorf("member stats: status=%d dead_jobs=%d, want 200/0 (admin-only)", code, member.DeadJobs)
	}
}

func TestProcessingPausePerSystem(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	const path = "/api/processing/?system=S02"
	admin := adminPrincipal(1)
	member := memberPrincipal(6)
	check := func(paused bool) {
		t.Helper()
		code, selected := doStatsPath(t, s, "/api/stats/?system=S02", member)
		if code != 200 || selected.ProcessingPaused != paused {
			t.Fatalf("S02 member: status=%d paused=%t, want 200/%t", code, selected.ProcessingPaused, paused)
		}
		code, other := doStats(t, s, admin)
		if code != 200 || other.ProcessingPaused {
			t.Fatalf("default system: status=%d paused=%t, want 200/false", code, other.ProcessingPaused)
		}
	}
	check(false)
	for _, tc := range []struct {
		path, body string
		p          *pluginapi.Principal
		status     int
	}{
		{path, `{"paused":true}`, nil, 401},
		{path, `{"paused":true}`, member, 403},
		{path, `{"paused":true}`, adminPrincipal(6), 403}, // stale role
		{"/api/processing/?system=S99", `{"paused":true}`, admin, 404},
		{path, `{}`, admin, 400},
		{path, `{"paused":null}`, admin, 400},
		{path, `{"paused":"true"}`, admin, 400},
		{path, `{"paused":true,"system":"S01"}`, admin, 400},
	} {
		w := systemsBoundaryRequest(mux, "PUT", tc.path, tc.body, tc.p)
		if w.Code != tc.status {
			t.Fatalf("PUT %s %s as %+v: status=%d body=%s, want %d", tc.path, tc.body, tc.p, w.Code, w.Body, tc.status)
		}
	}
	check(false)
	for _, paused := range []bool{true, true, false} {
		body := `{"paused":false}`
		if paused {
			body = `{"paused":true}`
		}
		w := systemsBoundaryRequest(mux, "PUT", path, body, admin)
		var out struct {
			Paused *bool `json:"paused"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Paused == nil || *out.Paused != paused {
			t.Fatalf("PUT %s: status=%d body=%s", body, w.Code, w.Body)
		}
		check(paused)
	}
}

func TestStats_ProcessingAttentionOnlyForVisibleLiveDocuments(t *testing.T) {
	s, _ := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	member := memberPrincipal(5)
	check := func(want bool) {
		t.Helper()
		code, stats := doStats(t, s, member)
		if code != 200 || stats.ProcessingAttention != want {
			t.Fatalf("status=%d attention=%t, want 200/%t", code, stats.ProcessingAttention, want)
		}
	}
	check(true) // 101 is encrypted.
	if _, err := s.DB.ExecWrite(t.Context(), `
		UPDATE documents SET encryption_state='decrypted' WHERE id=101;
		UPDATE documents SET encryption_state='encrypted' WHERE id IN (102,104);
		INSERT INTO jobs(system_id,doc_id,kind,state,next_run_at,created_at,updated_at) VALUES
			(1,102,'post-ingest','dead',0,0,0),
			(1,104,'post-ingest','dead',0,0,0),
			(2,201,'post-ingest','dead',0,0,0),
			(1,101,'render','dead',0,0,0),
			(1,103,'post-classify','dead',0,0,0),
			(1,103,'post-ingest','pending',0,0,0)`); err != nil {
		t.Fatal(err)
	}
	check(false) // Hidden, trashed, foreign, unrelated or still processing.
	if _, err := s.DB.ExecWrite(t.Context(), `UPDATE jobs SET state='done' WHERE doc_id=103 AND state='pending'`); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestStats_ProcessingCountsVisibleUnfinishedDocuments(t *testing.T) {
	s := newStatsServer(t)
	now := time.Now().Unix()
	cat := seedStatsJDInbox(t, s.DB)
	reading := seedStatsDoc(t, s.DB, 2, "sha_reading", "reading", cat, false, now)
	retrying := seedStatsDoc(t, s.DB, 2, "sha_retrying", "retrying", cat, false, now)
	classifying := seedStatsDoc(t, s.DB, 2, "sha_classifying", "classifying", cat, false, now)
	finished := seedStatsDoc(t, s.DB, 2, "sha_finished", "finished", cat, false, now)
	trashed := seedStatsDoc(t, s.DB, 2, "sha_trashed", "trashed", cat, true, now)
	hidden := seedStatsDoc(t, s.DB, 3, "sha_hidden", "hidden", cat, false, now)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		UPDATE users SET role = 'member' WHERE id IN (2, 3);
		INSERT INTO jobs(system_id, doc_id, kind, state, next_run_at, created_at, updated_at)
		VALUES (1, ?, 'post-ingest', 'running', 0, 0, 0),
		       (1, ?, 'post-classify', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'done', 0, 0, 0),
		       (1, ?, 'post-classify', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'dead', 0, 0, 0),
		       (1, ?, 'render', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'pending', 0, 0, 0),
		       (1, ?, 'post-ingest', 'pending', 0, 0, 0)
	`, reading, reading, retrying, retrying, classifying, classifying, finished, finished, trashed, hidden); err != nil {
		t.Fatal(err)
	}

	code, member := doStats(t, s, memberPrincipal(2))
	if code != 200 || member.ProcessingReading != 2 || member.ProcessingClassifying != 1 {
		t.Fatalf("member processing: status=%d reading=%d classifying=%d, want 200/2/1",
			code, member.ProcessingReading, member.ProcessingClassifying)
	}
	code, admin := doStats(t, s, adminPrincipal(1))
	if code != 200 || admin.ProcessingReading != 3 || admin.ProcessingClassifying != 1 {
		t.Fatalf("admin processing: status=%d reading=%d classifying=%d, want 200/3/1",
			code, admin.ProcessingReading, admin.ProcessingClassifying)
	}

	// The processing pill links to is:processing, which must list the same documents.
	listCode, rows, count := doList(t, s, "/api/documents/?q="+url.QueryEscape("is:processing"), memberPrincipal(2))
	got := map[int64]bool{}
	for _, row := range rows {
		got[row.ID] = true
	}
	if listCode != 200 || count != 3 || !got[reading] || !got[retrying] || !got[classifying] {
		t.Fatalf("is:processing: status=%d count=%d rows=%v, want reading, retrying and classifying", listCode, count, got)
	}
}

func TestStats_PendingApprovalsMatchesActionableInbox(t *testing.T) {
	s := newStatsServer(t)
	liveDoc := seedApprovalDocument(t, s.DB, "stats-live", 2, false)
	trashedDoc := seedApprovalDocument(t, s.DB, "stats-trashed", 2, true)
	seedApprovalDocument(t, s.DB, "stats-stale", 0, false)
	seedUser(t, s.DB, 5)
	if _, err := s.DB.Write.ExecContext(context.Background(), `UPDATE users SET role = 'member' WHERE id = 5`); err != nil {
		t.Fatal(err)
	}

	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{DocID: &liveDoc, Assignee: "user:5"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{DocID: &trashedDoc, Assignee: "user:5"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{Assignee: "user:5", Status: "claimed"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{
		Slug:     "rescan-proposal",
		Vars:     map[string]any{"kind": "ocr", "current_version": 2},
		Assignee: "user:5",
	})

	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{DocID: &liveDoc, Assignee: "role:admin"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{DocID: &trashedDoc, Assignee: "role:admin"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{Assignee: "role:admin", Status: "claimed"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{
		Slug:     "rescan-proposal",
		Vars:     map[string]any{"kind": "ocr", "current_version": 2},
		Assignee: "role:admin",
	})

	code, member := doStats(t, s, memberPrincipal(5))
	if code != 200 || member.PendingApprovals != 2 {
		t.Fatalf("assignment without document access: status=%d pending=%d, want 200/2", code, member.PendingApprovals)
	}
	// Assignment alone does not grant document access. Grant both documents so
	// the trashed task is excluded for its lifecycle state, not a missing ACL.
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO object_acls(object_kind, object_id, principal_kind, principal_id, perm_bits, created_at)
		VALUES ('document', ?, 'user', 5, 1, 0), ('document', ?, 'user', 5, 1, 0)
	`, liveDoc, trashedDoc); err != nil {
		t.Fatal(err)
	}
	code, member = doStats(t, s, memberPrincipal(5))
	if code != 200 || member.PendingApprovals != 3 {
		t.Fatalf("member stats: status=%d pending=%d, want 200/3", code, member.PendingApprovals)
	}
	code, admin := doStats(t, s, adminPrincipal(1))
	if code != 200 || admin.PendingApprovals != 3 {
		t.Fatalf("admin stats: status=%d pending=%d, want 200/3", code, admin.PendingApprovals)
	}
}
