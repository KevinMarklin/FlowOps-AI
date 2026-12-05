package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"flowops-ai/internal/security"
	"flowops-ai/internal/workflows"
)

func TestWorkflowDraftExplicitSaveStaysInactive(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('draft-org','Draft test','x','draft-org'); INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash) VALUES('draft-admin','draft-org','Admin','draft@example.org','admin','draft-admin')`)
	if err != nil {
		t.Fatal(err)
	}
	ctx = security.WithPrincipal(ctx, security.Principal{ID: "draft-admin", TenantID: "draft-org", Role: "admin"})
	callbacks, _ := security.NewCallbacks("")
	h := NewTicketsHandler(db, nil, nil).WithCallbacks(callbacks)
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) { return validWorkflowDraft, true, nil }
	w := httptest.NewRecorder()
	h.WorkflowDraft(w, httptest.NewRequest("POST", "/api/v1/workflows/draft", strings.NewReader(`{"description":"Согласовать закупку оборудования"}`)).WithContext(ctx))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result workflowDraft
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Definition == nil {
		t.Fatal("missing draft")
	}
	var count int
	if err = db.QueryRow(ctx, `SELECT COUNT(*) FROM workflow_definitions WHERE tenant_id='draft-org'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("generation persisted a definition", err, count)
	}
	raw, _ := json.Marshal(result.Definition)
	w = httptest.NewRecorder()
	h.WorkflowDefinitions(w, httptest.NewRequest("POST", "/api/v1/workflows", strings.NewReader(string(raw))).WithContext(ctx))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var saved workflows.Definition
	if json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.Active || saved.Revision != 1 {
		t.Fatal("saved draft unexpectedly active or unversioned")
	}
	if err = db.QueryRow(ctx, `SELECT COUNT(*) FROM workflow_runs WHERE tenant_id='draft-org'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("saving started a workflow", err, count)
	}
}
