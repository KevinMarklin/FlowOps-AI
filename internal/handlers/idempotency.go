package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"time"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errRequestConflict = errors.New("idempotency key already belongs to a different request")
var errRequestKey = errors.New("invalid idempotency key")
var requestKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type keyLockEntry struct {
	ch   chan struct{}
	refs int
}

type keyLocker struct {
	mu    sync.Mutex
	locks map[string]*keyLockEntry
}

func (l *keyLocker) acquire(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = make(map[string]*keyLockEntry)
	}
	entry, ok := l.locks[key]
	if !ok {
		entry = &keyLockEntry{ch: make(chan struct{}, 1)}
		l.locks[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		return func() {
			<-entry.ch
			l.mu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(l.locks, key)
			}
			l.mu.Unlock()
		}, nil
	case <-ctx.Done():
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.locks, key)
		}
		l.mu.Unlock()
		return nil, ctx.Err()
	}
}

type creationGate struct {
	db                          *pgxpool.Pool
	slots                       chan struct{}
	releaseKey                  func()
	releaseSlot                 func()
	query                       rowQuerier
	tx                          pgx.Tx
	tenant, scope, key, payload string
	existing                    *models.Ticket
}

func requestHash(value []byte) string { sum := sha256.Sum256(value); return hex.EncodeToString(sum[:]) }

// beginCreation serializes identical idempotency keys in process memory without
// holding an open PostgreSQL transaction or advisory lock across external AI
// HTTP calls. Call beginWrite right before inserting into PostgreSQL to open
// the short atomic commit transaction.
func (h *TicketsHandler) beginCreation(ctx context.Context, namespace, scope, key string, payload any) (*creationGate, error) {
	g := &creationGate{db: h.db, slots: h.creationSlots, query: h.db}
	if key == "" {
		return g, nil
	}
	if !requestKeyPattern.MatchString(key) {
		return nil, errRequestKey
	}
	encoded, err := json.Marshal(struct {
		Tenant, Requester string
		Request           any
	}{security.TenantID(ctx), security.RequesterID(ctx), payload})
	if err != nil {
		return nil, err
	}
	g.tenant, g.scope, g.key, g.payload = namespace, requestHash([]byte(scope)), requestHash([]byte(key)), requestHash(encoded)

	unlock, err := h.keyLocks.acquire(ctx, g.tenant+":"+g.scope+":"+g.key)
	if err != nil {
		return nil, err
	}
	g.releaseKey = unlock

	if found, err := g.lookupExisting(ctx, h.db); err != nil {
		g.close(ctx)
		return nil, err
	} else if found {
		return g, nil
	}
	return g, nil
}

func (g *creationGate) lookupExisting(ctx context.Context, q rowQuerier) (bool, error) {
	var previous string
	var id int
	err := q.QueryRow(ctx, `SELECT payload_hash,ticket_id FROM ticket_requests WHERE tenant_id=$1 AND scope_hash=$2 AND key_hash=$3`, g.tenant, g.scope, g.key).Scan(&previous, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if previous != g.payload {
		return false, errRequestConflict
	}
	ticket := models.Ticket{}
	var assetRaw, traceRaw []byte
	err = q.QueryRow(ctx, `SELECT id,user_email,COALESCE(channel,'web'),COALESCE(subject,''),COALESCE(callback_url,''),raw_text,department,priority,extracted_summary,rag_answer,operator_reply,pii_masked_count,pii_masked_types,status,created_at,delivery_status,COALESCE(asset_id,''),asset_snapshot,ai_trace FROM tickets WHERE tenant_id=$1 AND id=$2 AND requester_id=$3`, security.TenantID(ctx), id, security.RequesterID(ctx)).Scan(&ticket.ID, &ticket.UserEmail, &ticket.Channel, &ticket.Subject, &ticket.CallbackURL, &ticket.RawText, &ticket.Department, &ticket.Priority, &ticket.ExtractedSummary, &ticket.RAGAnswer, &ticket.OperatorReply, &ticket.PIIMaskedCount, &ticket.PIIMaskedTypes, &ticket.Status, &ticket.CreatedAt, &ticket.DeliveryStatus, &ticket.AssetID, &assetRaw, &traceRaw)
	if err != nil {
		return false, err
	}
	ticket.Asset = parseTicketAsset(assetRaw)
	if len(traceRaw) > 0 {
		ticket.AITrace = json.RawMessage(traceRaw)
	}
	g.existing = &ticket
	return true, nil
}

// beginWrite opens the short atomic DB transaction immediately before INSERT,
// acquiring a PostgreSQL advisory lock for multi-replica deduplication.
func (g *creationGate) beginWrite(ctx context.Context) error {
	if g == nil || g.key == "" || g.tx != nil {
		return nil
	}
	if g.slots != nil {
		select {
		case g.slots <- struct{}{}:
			g.releaseSlot = func() { <-g.slots }
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for {
		tx, err := g.db.Begin(ctx)
		if err != nil {
			return err
		}
		var acquired bool
		err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, g.tenant+":"+g.scope+":"+g.key).Scan(&acquired)
		if err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if acquired {
			g.tx = tx
			g.query = tx
			break
		}
		_ = tx.Rollback(ctx)
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	found, err := g.lookupExisting(ctx, g.tx)
	if err != nil {
		return err
	}
	if found {
		_ = g.tx.Rollback(ctx)
		g.tx = nil
		g.query = g.db
	}
	return nil
}

func (g *creationGate) close(ctx context.Context) {
	if g != nil {
		if g.tx != nil {
			_ = g.tx.Rollback(ctx)
			g.tx = nil
		}
		if g.releaseSlot != nil {
			g.releaseSlot()
			g.releaseSlot = nil
		}
		if g.releaseKey != nil {
			g.releaseKey()
			g.releaseKey = nil
		}
	}
}
func (g *creationGate) finish(ctx context.Context, id int) error {
	if g.tx == nil {
		return nil
	}
	if _, err := g.tx.Exec(ctx, `INSERT INTO ticket_requests(tenant_id,scope_hash,key_hash,payload_hash,ticket_id) VALUES($1,$2,$3,$4,$5)`, g.tenant, g.scope, g.key, g.payload, id); err != nil {
		return err
	}
	err := g.tx.Commit(ctx)
	g.tx = nil
	return err
}

func writeCreationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, security.ErrWorkspaceSuspended):
		writeWorkspaceSuspended(w, "Организация временно приостановлена: приём новых заявок отключён.")
	case errors.Is(err, security.ErrRequesterRateLimited):
		writeError(w, 429, security.RequesterRateLimitReply)
	case errors.Is(err, security.ErrRequesterVerificationNeeded):
		writeError(w, 403, "Для отправки обращения подтвердите корпоративную почту.")
	case errors.Is(err, errRequestKey):
		writeError(w, 400, "Некорректный ключ повторной отправки")
	case errors.Is(err, errRequestConflict):
		writeError(w, 409, "Этот ключ уже использован для другого обращения или аккаунта")
	default:
		writeError(w, 503, "Не удалось подтвердить сохранение обращения. Повторите запрос с тем же ключом")
	}
}
