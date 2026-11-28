package delivery

import (
	"context"
	"os"
	"testing"

	"flowops-ai/internal/database"
	"flowops-ai/internal/security"
)

func TestRefreshTicketDoesNotReCloseReopenedTicket(t *testing.T) {
	dsn := os.Getenv("FLOWOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FLOWOPS_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := database.NewPool(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	tenant := "reopen-delivery-test"
	_, _ = pool.Exec(ctx, `DELETE FROM tickets WHERE tenant_id=$1`, tenant)
	_, _ = pool.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Reopen Test','x','reopen-delivery-hash') ON CONFLICT DO NOTHING`, tenant)
	tCtx := security.WithTenantID(ctx, tenant)

	var ticketID int
	if err := pool.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@example.org','web','Нужна помощь','IT','medium','closed') RETURNING id`, tenant).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	// Historical close audit log exists from when the ticket was first closed.
	if _, err := pool.Exec(ctx, `INSERT INTO audit_logs(tenant_id,event_type,actor,ticket_id,details) VALUES($1,'TICKET_CLOSED','admin',$2,'solved')`, tenant, ticketID); err != nil {
		t.Fatal(err)
	}
	// Reopen the ticket, then simulate operator dialogue reply + delivery ack.
	if _, err := pool.Exec(ctx, `UPDATE tickets SET status='assigned_to_operator' WHERE tenant_id=$1 AND id=$2`, tenant, ticketID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tickets SET status='awaiting_confirmation',operator_reply='Перепроверили доступ' WHERE tenant_id=$1 AND id=$2`, tenant, ticketID); err != nil {
		t.Fatal(err)
	}
	var msgID int64
	if err := pool.QueryRow(ctx, `INSERT INTO ticket_messages(tenant_id,ticket_id,role,actor,body,source_key) VALUES($1,$2,'operator','op-1','Перепроверили доступ','op-reply-1') RETURNING id`, tenant, ticketID).Scan(&msgID); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := EnqueueConversationMessage(tCtx, tx, ticketID, msgID, "email", "u@example.org", "", "Перепроверили доступ"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	q := New(pool, func(context.Context, Message) error { return nil })
	worked, err := q.ProcessOnce(ctx)
	if err != nil || !worked {
		t.Fatalf("delivery queue did not process reply: worked=%v err=%v", worked, err)
	}
	var status, deliveryStatus string
	if err := pool.QueryRow(ctx, `SELECT status,delivery_status FROM tickets WHERE tenant_id=$1 AND id=$2`, tenant, ticketID).Scan(&status, &deliveryStatus); err != nil {
		t.Fatal(err)
	}
	if status == "closed" {
		t.Fatalf("reopened ticket was silently re-closed by RefreshTicket: status=%s delivery_status=%s", status, deliveryStatus)
	}
	if status != "awaiting_confirmation" || deliveryStatus != "sent" {
		t.Fatalf("unexpected status after reply ack: status=%s delivery_status=%s", status, deliveryStatus)
	}
}
