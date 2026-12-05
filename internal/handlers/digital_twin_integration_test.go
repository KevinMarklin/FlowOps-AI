package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
)

func TestDigitalTwinSnapshotIsolationAndObservedFlows(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('twin-a','Twin A','x','twin-a'),('twin-b','Twin B','x','twin-b');
INSERT INTO app_settings(tenant_id,platform_config) VALUES('twin-a','{"timezone":"UTC","sla":{"clock":"calendar"},"process":{"pause_statuses":["waiting_employee"]}}');
INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash) VALUES('twin-operator','twin-a','PRIVATE_NAME','private@example.org','operator','twin-operator');
INSERT INTO organization_units(tenant_id,id,name,routing_code,active) VALUES('twin-a','root','Organization','',true),('twin-b','foreign','FOREIGN_UNIT','IT',true);
INSERT INTO organization_units(tenant_id,id,parent_id,name,routing_code,active) VALUES('twin-a','it','root','IT department','IT',true),('twin-a','hr','root','HR department','HR',false);
INSERT INTO organization_unit_members(tenant_id,unit_id,member_id,relation) VALUES('twin-a','it','twin-operator','member'),('twin-a','it','twin-operator','manager');`)
	if err != nil {
		t.Fatal(err)
	}
	var ticket int
	if err = db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,raw_text,department,status,created_at,resolution_due_at) VALUES('twin-a','person@example.org','PRIVATE_CANARY','IT','new',(NOW() AT TIME ZONE 'UTC')-INTERVAL '400 days',NOW()-INTERVAL '2 hours') RETURNING id`).Scan(&ticket); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,resolution_due_at,sla_paused_at,assignee_id,sla_policy_snapshot) VALUES('twin-a','PRIVATE_HR','HR','waiting_employee',NOW()-INTERVAL '1 hour',NOW(),'twin-operator','{"process":{"pause_statuses":["waiting_employee"]}}');
INSERT INTO tickets(tenant_id,raw_text,department,status) VALUES('twin-a','PRIVATE_NONE','','new'),('twin-a','PRIVATE_CLOSED','IT','closed'),('twin-b','FOREIGN_TICKET','SecretDept','new');
INSERT INTO ticket_events(tenant_id,ticket_id,event_type,origin,occurred_at,payload) VALUES
('twin-a',$1,'department_changed','observed',NOW()-INTERVAL '1 hour','{"from":"HR","to":"IT"}'),
('twin-a',$1,'department_changed','observed',NOW()-INTERVAL '30 minutes','{"from":"HR","to":"IT"}'),
('twin-a',$1,'department_changed','reconstructed',NOW()-INTERVAL '20 minutes','{"from":"IT","to":"HR"}'),
('twin-a',$1,'department_changed','observed',NOW()-INTERVAL '400 days','{"from":"IT","to":"HR"}');
UPDATE tickets SET resolution_due_at=NOW()-INTERVAL '2 hours' WHERE tenant_id='twin-a' AND department IN ('IT','HR');
INSERT INTO workflow_definitions(tenant_id,id,name,definition) VALUES('twin-a','wf','Workflow','{"nodes":[{"id":"a","kind":"approve"},{"id":"b","kind":"approve"}]}');
INSERT INTO workflow_runs(id,tenant_id,ticket_id,definition_id,definition,requester_id,request_key,deadline) VALUES('twin-run','twin-a',$1,'wf','{"nodes":[{"id":"a","kind":"approve"},{"id":"b","kind":"approve"}]}','twin-operator','test',NOW()+INTERVAL '1 day');
INSERT INTO workflow_steps(run_id,node_id,state,started_at) VALUES('twin-run','a','waiting',NOW()-INTERVAL '26 hours'),('twin-run','b','waiting',NOW()-INTERVAL '2 hours');`, pgx.QueryExecModeSimpleProtocol, ticket)
	if err != nil {
		t.Fatal(err)
	}
	h := NewTicketsHandler(db, nil, nil)
	request := func(role, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "reader", TenantID: "twin-a", Role: role}))
		h.DigitalTwin(w, r)
		return w
	}
	for _, role := range []string{"admin", "analyst"} {
		w := request(role, "/api/analytics/digital-twin")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var s TwinSnapshot
		if json.Unmarshal(w.Body.Bytes(), &s) != nil {
			t.Fatal("invalid snapshot")
		}
		if s.TotalOpen != 3 || s.TransferEvents != 2 || s.TransferredTickets != 1 || len(s.Flows) != 1 {
			t.Fatalf("wrong snapshot: %+v", s)
		}
		if s.Flows[0].From != "hr" || s.Flows[0].To != "it" {
			t.Fatal(s.Flows)
		}
		foundVirtual := false
		for _, n := range s.Nodes {
			switch n.ID {
			case "it":
				if n.Open != 1 || n.Operators != 1 || n.Members != 1 || n.Unassigned != 1 || n.OverdueResolution != 1 || n.OldestOpenSeconds < 399*86400 || n.OpenPerOperator == nil || *n.OpenPerOperator != 1 {
					t.Fatal(n)
				}
			case "hr":
				if n.Active || n.OverdueResolution != 0 || n.WaitingEmployee != 1 {
					t.Fatal(n)
				}
			}
			foundVirtual = foundVirtual || n.Virtual && n.RoutingCode == "Unassigned"
		}
		if !foundVirtual {
			t.Fatal("unmapped routing code disappeared")
		}
		if len(s.Waits) != 1 || s.Waits[0].Steps != 2 || s.Waits[0].LongWaiting != 1 {
			t.Fatal(s.Waits)
		}
		for _, secret := range []string{"PRIVATE_", "FOREIGN_", "private@example.org", "twin-operator", "person@example.org", "SecretDept"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("private or foreign data leaked", secret)
			}
		}
	}
	for _, role := range []string{"employee", "operator"} {
		if w := request(role, "/api/analytics/digital-twin"); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	if w := request("analyst", "/api/analytics/digital-twin?department=IT"); w.Code != 400 {
		t.Fatal("unsupported filter silently ignored")
	}
	if w := request("analyst", "/api/analytics/digital-twin?from=2020-01-01&to=2026-01-01"); w.Code != 400 {
		t.Fatal("unbounded period accepted")
	}
}
