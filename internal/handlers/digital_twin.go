package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"time"

	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
)

type TwinNode struct {
	ID                string   `json:"id"`
	ParentID          string   `json:"parent_id"`
	Name              string   `json:"name"`
	RoutingCode       string   `json:"routing_code"`
	Active            bool     `json:"active"`
	Virtual           bool     `json:"virtual"`
	Members           int      `json:"members"`
	Operators         int      `json:"operators"`
	Open              int      `json:"open"`
	Unassigned        int      `json:"unassigned"`
	WaitingEmployee   int      `json:"waiting_employee"`
	OverdueResolution int      `json:"overdue_resolution"`
	OldestOpenSeconds float64  `json:"oldest_open_seconds"`
	OpenPerOperator   *float64 `json:"open_per_operator"`
}
type TwinFlow struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Events  int    `json:"events"`
	Tickets int    `json:"tickets"`
}
type TwinWait struct {
	NodeID        string  `json:"node_id"`
	Kind          string  `json:"kind"`
	Steps         int     `json:"steps"`
	LongWaiting   int     `json:"long_waiting"`
	OldestSeconds float64 `json:"oldest_seconds"`
}
type TwinSignal struct {
	NodeID   string `json:"node_id"`
	Kind     string `json:"kind"`
	Count    int    `json:"count"`
	Severity string `json:"severity"`
}
type TwinSnapshot struct {
	ObservedAt         time.Time    `json:"observed_at"`
	From               time.Time    `json:"from"`
	To                 time.Time    `json:"to"`
	Timezone           string       `json:"timezone"`
	Nodes              []TwinNode   `json:"nodes"`
	Flows              []TwinFlow   `json:"flows"`
	Waits              []TwinWait   `json:"waits"`
	Signals            []TwinSignal `json:"signals"`
	TotalOpen          int          `json:"total_open"`
	TransferEvents     int          `json:"transfer_events"`
	TransferredTickets int          `json:"transferred_tickets"`
	Warnings           []string     `json:"warnings"`
}

const twinTransfers = ` FROM ticket_events e JOIN tickets t ON t.tenant_id=e.tenant_id AND t.id=e.ticket_id WHERE e.tenant_id=$1 AND e.origin='observed' AND e.event_type='department_changed' AND e.occurred_at >= $2 AND e.occurred_at < $3 AND COALESCE(NULLIF(e.payload->>'from',''),'Unassigned') <> COALESCE(NULLIF(e.payload->>'to',''),'Unassigned')`

// DigitalTwin is a read-only organizational snapshot, not an inferred causal
// model. Workload is current; arrows describe observed events in a period.
func (h *TicketsHandler) DigitalTwin(w http.ResponseWriter, r *http.Request) {
	p, ok := analyticsPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	for key := range r.URL.Query() {
		if key != "from" && key != "to" {
			writeError(w, 400, "Карта поддерживает только даты from и to")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cfg, err := settings.LoadPlatform(ctx, h.db, p.TenantID)
	if err != nil {
		writeError(w, 503, "Настройки организации недоступны")
		return
	}
	f, err := readAnalyticsFilters(r, cfg)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	tx, err := h.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		writeError(w, 503, "Карта недоступна")
		return
	}
	defer tx.Rollback(ctx)
	fail := func() {
		writeError(w, 503, "Не удалось прочитать данные цифрового двойника")
	}
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='15s'`); err != nil {
		fail()
		return
	}
	s := TwinSnapshot{From: f.From, To: f.To, Timezone: cfg.Timezone, Nodes: []TwinNode{}, Flows: []TwinFlow{}, Waits: []TwinWait{}, Signals: []TwinSignal{}, Warnings: []string{
		"Нагрузка и ожидания показаны на момент снимка по всем открытым обращениям. Период ограничивает только записанные переводы.",
		"Структурные связи не означают движение тикетов. Стрелки переводов не доказывают причину задержки; неполная история не восстанавливается.",
		"Просрочка учитывает только срок решения открытого обращения без действующей паузы SLA. Возраст — календарное время.",
		"Число операторов — активные участники с ролью оператора/администратора, явно включённые в подразделение; это не штатная мощность и не доступность сейчас.",
	}}
	if err = tx.QueryRow(ctx, `SELECT NOW()`).Scan(&s.ObservedAt); err != nil {
		fail()
		return
	}
	rows, err := tx.Query(ctx, `SELECT u.id,COALESCE(u.parent_id,''),u.name,u.routing_code,u.active,
 (SELECT COUNT(DISTINCT m.id) FROM organization_unit_members x JOIN workspace_members m ON m.tenant_id=x.tenant_id AND m.id=x.member_id WHERE x.tenant_id=u.tenant_id AND x.unit_id=u.id AND m.is_active),
 (SELECT COUNT(DISTINCT m.id) FROM organization_unit_members x JOIN workspace_members m ON m.tenant_id=x.tenant_id AND m.id=x.member_id WHERE x.tenant_id=u.tenant_id AND x.unit_id=u.id AND m.is_active AND m.role IN ('operator','admin'))
 FROM organization_units u WHERE tenant_id=$1 ORDER BY u.name,u.id LIMIT 501`, p.TenantID)
	if err != nil {
		fail()
		return
	}
	for rows.Next() {
		var n TwinNode
		if err = rows.Scan(&n.ID, &n.ParentID, &n.Name, &n.RoutingCode, &n.Active, &n.Members, &n.Operators); err != nil {
			break
		}
		s.Nodes = append(s.Nodes, n)
	}
	rowErr := rows.Err()
	rows.Close()
	if err != nil || rowErr != nil {
		fail()
		return
	}
	if len(s.Nodes) > 500 {
		writeError(w, 422, "Карта поддерживает до 500 подразделений")
		return
	}
	byRoute := map[string]int{}
	for i, n := range s.Nodes {
		if n.RoutingCode != "" {
			byRoute[n.RoutingCode] = i
		}
	}
	ensure := func(code string) int {
		if code == "" {
			code = "Unassigned"
		}
		if i, exists := byRoute[code]; exists {
			return i
		}
		hash := sha256.Sum256([]byte(code))
		name := code
		if code == "Unassigned" {
			name = "Без подразделения"
		}
		i := len(s.Nodes)
		s.Nodes = append(s.Nodes, TwinNode{ID: "route_" + hex.EncodeToString(hash[:]), Name: name, RoutingCode: code, Active: true, Virtual: true})
		byRoute[code] = i
		return i
	}
	rows, err = tx.Query(ctx, `SELECT COALESCE(NULLIF(department,''),'Unassigned'),COUNT(*),COUNT(*) FILTER(WHERE COALESCE(assignee_id,'')=''),COUNT(*) FILTER(WHERE status IN ('waiting_employee','awaiting_confirmation')),COUNT(*) FILTER(WHERE resolution_due_at<$2 AND sla_paused_at IS NULL),COALESCE(MAX(GREATEST(0,EXTRACT(EPOCH FROM $2::timestamptz-(created_at AT TIME ZONE 'UTC')))),0) FROM tickets WHERE tenant_id=$1 AND status NOT IN ('closed','auto_resolved') GROUP BY 1 ORDER BY 1 LIMIT 501`, p.TenantID, s.ObservedAt)
	if err != nil {
		fail()
		return
	}
	groups := 0
	for rows.Next() {
		var code string
		var open, unassigned, waiting, overdue int
		var age float64
		if err = rows.Scan(&code, &open, &unassigned, &waiting, &overdue, &age); err != nil {
			break
		}
		groups++
		i := ensure(code)
		n := &s.Nodes[i]
		n.Open = open
		n.Unassigned = unassigned
		n.WaitingEmployee = waiting
		n.OverdueResolution = overdue
		n.OldestOpenSeconds = age
		s.TotalOpen += open
	}
	rowErr = rows.Err()
	rows.Close()
	if err != nil || rowErr != nil {
		fail()
		return
	}
	if groups > 500 {
		writeError(w, 422, "Слишком много кодов маршрутизации для одной карты")
		return
	}
	if err = tx.QueryRow(ctx, `SELECT COUNT(*),COUNT(DISTINCT e.ticket_id)`+twinTransfers, p.TenantID, f.From, f.To).Scan(&s.TransferEvents, &s.TransferredTickets); err != nil {
		fail()
		return
	}
	rows, err = tx.Query(ctx, `SELECT COALESCE(NULLIF(e.payload->>'from',''),'Unassigned'),COALESCE(NULLIF(e.payload->>'to',''),'Unassigned'),COUNT(*),COUNT(DISTINCT e.ticket_id)`+twinTransfers+` GROUP BY 1,2 ORDER BY COUNT(*) DESC,1,2 LIMIT 201`, p.TenantID, f.From, f.To)
	if err != nil {
		fail()
		return
	}
	for rows.Next() {
		var a, b string
		var flow TwinFlow
		if err = rows.Scan(&a, &b, &flow.Events, &flow.Tickets); err != nil {
			break
		}
		fromIndex := ensure(a)
		flow.From = s.Nodes[fromIndex].ID
		toIndex := ensure(b)
		flow.To = s.Nodes[toIndex].ID
		s.Flows = append(s.Flows, flow)
	}
	rowErr = rows.Err()
	rows.Close()
	if err != nil || rowErr != nil {
		fail()
		return
	}
	if len(s.Flows) > 200 {
		s.Flows = s.Flows[:200]
		s.Warnings = append(s.Warnings, "Показаны 200 самых частых направлений переводов; общий счётчик включает остальные.")
	}
	if s.TransferEvents == 0 {
		s.Warnings = append(s.Warnings, "За период нет записанных наблюдаемых переводов. Отсутствие стрелок не доказывает отсутствие взаимодействия подразделений.")
	}
	rows, err = tx.Query(ctx, `SELECT COALESCE(NULLIF(t.department,''),'Unassigned'),n->>'kind',COUNT(*),COUNT(*) FILTER(WHERE s.started_at <= $2::timestamptz-INTERVAL '24 hours'),MAX(GREATEST(0,EXTRACT(EPOCH FROM $2::timestamptz-s.started_at))) FROM workflow_steps s JOIN workflow_runs r ON r.id=s.run_id JOIN tickets t ON t.tenant_id=r.tenant_id AND t.id=r.ticket_id CROSS JOIN jsonb_array_elements(r.definition->'nodes') n WHERE r.tenant_id=$1 AND r.state='running' AND t.status NOT IN ('closed','auto_resolved') AND s.state='waiting' AND s.started_at IS NOT NULL AND n->>'id'=s.node_id GROUP BY 1,2 ORDER BY 1,2 LIMIT 201`, p.TenantID, s.ObservedAt)
	if err != nil {
		fail()
		return
	}
	for rows.Next() {
		var code string
		var wait TwinWait
		if err = rows.Scan(&code, &wait.Kind, &wait.Steps, &wait.LongWaiting, &wait.OldestSeconds); err != nil {
			break
		}
		nodeIndex := ensure(code)
		wait.NodeID = s.Nodes[nodeIndex].ID
		s.Waits = append(s.Waits, wait)
	}
	rowErr = rows.Err()
	rows.Close()
	if err != nil || rowErr != nil {
		fail()
		return
	}
	if len(s.Waits) > 200 {
		s.Waits = s.Waits[:200]
		s.Warnings = append(s.Warnings, "Показаны первые 200 групп ожидающих шагов процессов.")
	}
	if err = tx.Commit(ctx); err != nil {
		fail()
		return
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Operators > 0 {
			ratio := float64(n.Open) / float64(n.Operators)
			n.OpenPerOperator = &ratio
		}
	}
	s.Signals = twinSignals(s.Nodes, s.Waits)
	sort.Slice(s.Nodes, func(i, j int) bool {
		if s.Nodes[i].Name == s.Nodes[j].Name {
			return s.Nodes[i].ID < s.Nodes[j].ID
		}
		return s.Nodes[i].Name < s.Nodes[j].Name
	})
	writeJSON(w, 200, s)
}

func twinSignals(nodes []TwinNode, waits []TwinWait) []TwinSignal {
	result := []TwinSignal{}
	for _, n := range nodes {
		if n.OverdueResolution > 0 {
			result = append(result, TwinSignal{n.ID, "overdue_resolution", n.OverdueResolution, "high"})
		}
		if n.Unassigned > 0 {
			result = append(result, TwinSignal{n.ID, "unassigned", n.Unassigned, "attention"})
		}
		if n.Open > 0 && n.Operators == 0 {
			result = append(result, TwinSignal{n.ID, "no_mapped_operators", n.Open, "attention"})
		}
	}
	for _, w := range waits {
		if w.LongWaiting > 0 {
			result = append(result, TwinSignal{w.NodeID, "workflow_wait_24h", w.LongWaiting, "attention"})
		}
	}
	return result
}
