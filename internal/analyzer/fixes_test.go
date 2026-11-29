package analyzer

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"flowops-ai/internal/knowledge"
)

func TestSensitiveTopicPolicyAndMaskedPII(t *testing.T) {
	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	// Financial University demo queries must NEVER be blocked by sensitiveTopic.
	for _, allowed := range []string{
		"Как получить справку об обучении в Финансовом университете?",
		"Подскажите график работы деканата Финуниверситета",
		"Иванов Иван Иванович, тел +7 999 111-22-33, не работает Wi-Fi в корпусе",
		"Забыл пароль от корпоративной почты, как сбросить?",
		"Прошу согласовать служебную командировку в г. Казань. Проживание и перелёт планируются за счёт научного гранта факультета.",
		"Когда будет выплата суточных за командировку и как сдать авансовый отчёт?",
		"Нужна справка об оплате обучения для налогового вычета за 2025 год",
		"Сотрудник Иванов Иван Иванович, паспорт 4509 123456, счёт 40702810900000012345 — не подключается к порталу",
		`[{"id":1,"text":"Авансовый отчёт после командировки","department":"Accounting"}]`,
	} {
		if !ExternalModelInputAllowed(allowed) {
			t.Fatalf("expected input to be allowed: %q", allowed)
		}
	}
	// Sensitive topics and raw leaked secrets MUST still be blocked.
	for _, blocked := range []string{
		"Зарплата сотрудников и порядок выплаты премии",
		"Запрос по medical insurance policy",
		"Прошу направить расчётный счёт организации и реквизиты карты",
		"Передаю паспортные данные для оформления",
		"Мой одноразовый код OTP: 482910",
		"Проверьте CVV: 842 на карте",
		"Пароль: SuperSecretPassword123",
	} {
		if ExternalModelInputAllowed(blocked) {
			t.Fatalf("expected sensitive/secret input to be blocked: %q", blocked)
		}
	}
}

func TestHybridKBSearchCaseBWiFiAndCaseDMilitaryCertificate(t *testing.T) {
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	dir := t.TempDir()
	base, err := knowledge.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	base.SetManagedLoader(func(string) ([]knowledge.Document, error) {
		return []knowledge.Document{
			{
				Filename:   "kb-managed-fa_kb_wifi.md",
				Department: "IT",
				Title:      "Подключение к FA-WiFi в кампусе",
				Keywords:   []string{"fa-wifi", "wi-fi", "wifi", "вайфай", "вай-фай", "беспроводной интернет", "беспроводной", "интернет", "роутер", "сеть", "сеть кампуса"},
				Content:    "Выберите сеть FA-WiFi и авторизуйтесь учётными данными портала.",
			},
			{
				Filename:   "kb-managed-fa_kb_equipment.md",
				Department: "IT",
				Title:      "Неисправность оборудования в аудиториях и рабочих местах",
				Keywords:   []string{"проектор", "принтер", "мфу", "компьютер", "оборудование", "аудитория"},
				Content:    "Укажите корпус, аудиторию и признаки неисправности.",
			},
			{
				Filename:   "kb-managed-fa_kb_study_cert.md",
				Department: "Academic",
				Title:      "Справка об обучении — Финуниверситет",
				Keywords:   []string{"справка об обучении", "мфц", "студенческий офис", "месту требования", "подтверждение обучения"},
				Content:    "Откройте раздел «Студенческий офис» и оформите заявку на справку об обучении.",
			},
			{
				Filename:   "kb-managed-fa_kb_military_cert.md",
				Department: "HR",
				Title:      "Справка для военкомата и воинский учёт — Финуниверситет",
				Keywords:   []string{"военкомат", "военкомата", "военный комиссариат", "воинский учёт", "воинский учет", "отсрочка", "справка для военкомата", "справка в военкомат"},
				Content:    "Подайте запрос в военно-учётный стол Финуниверситета на справку Приложение №4.",
			},
		}, nil
	})
	a := New(base)

	// Case B: "беспроводной интернет в аудитории на ноутбуке" -> Wi-Fi (NOT equipment!).
	resB := a.Analyze(context.Background(), "Не работает беспроводной интернет в аудитории на ноутбуке")
	if resB.RAGAnswer == nil || resB.AnswerSource != "kb-managed-fa_kb_wifi.md" {
		t.Fatalf("Case B expected fa_kb_wifi, got source=%q dept=%q answer=%v", resB.AnswerSource, resB.Department, resB.RAGAnswer)
	}

	// Case D: "справка об обучении с гербовой печатью для военкомата" -> Military cert (NOT generic study cert!).
	resD := a.Analyze(context.Background(), "Как получить справку об обучении с гербовой печатью для военкомата?")
	if resD.RAGAnswer == nil || resD.AnswerSource != "kb-managed-fa_kb_military_cert.md" {
		t.Fatalf("Case D expected fa_kb_military_cert, got source=%q dept=%q answer=%v", resD.AnswerSource, resD.Department, resD.RAGAnswer)
	}

	// Even when department is pre-classified as Academic, military query must NOT match study cert!
	tenantBase, err := a.TenantKnowledge(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if wrong := tenantBase.FindRelevant("Как получить справку об обучении с гербовой печатью для военкомата?", "Academic"); wrong != nil {
		t.Fatalf("expected study cert excluded for military query in Academic dept, got %+v", wrong)
	}
}

func TestHybridSearchParallelEmbeddingsAndWeighting(t *testing.T) {
	dir := t.TempDir()
	base, err := knowledge.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := base.Add("IT", "Регламент оборудования ауд "+string(rune('A'+i)), []string{"аудитория", "ноутбук"}, "Проверьте кабель питания и проектор."); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := base.Add("IT", "Подключение к FA-WiFi", []string{"fa-wifi"}, "Авторизуйтесь в беспроводной сети кампуса FA-WiFi."); err != nil {
		t.Fatal(err)
	}

	var inFlight, maxInFlight atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(120 * time.Millisecond)

		var req struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		vec := []float64{0.1, 0.99, 0.0}
		if strings.Contains(req.Text, "FA-WiFi") || strings.Contains(req.Text, "без проводов") {
			vec = []float64{0.95, 0.31, 0.0}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": vec})
	}))
	defer server.Close()

	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("FLOWOPS_HYBRID_SEARCH", "true")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "true")

	target, _ := url.Parse(server.URL)
	origTransport := http.DefaultTransport
	http.DefaultTransport = rewriteHostTransport{target: target, base: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	a := New(base)
	started := time.Now()
	doc := a.findRelevantHybrid(context.Background(), base, "Не ловит сеть без проводов на ноутбуке в аудитории", "IT")
	elapsed := time.Since(started)
	if doc == nil || !strings.Contains(doc.Title, "FA-WiFi") {
		t.Fatalf("expected semantic FA-WiFi match to beat generic lexical match, got %+v", doc)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent embedding requests, maxInFlight=%d", maxInFlight.Load())
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("parallel embeddings took too long: %v", elapsed)
	}
}

func TestNumberedListSplittingHasNoOrphanTails(t *testing.T) {
	article := `Для подключения корпоративного VPN выполните шаги:
1. Установите клиент OpenVPN с внутреннего портала.
2. Импортируйте профиль из личного кабинета сотрудника.
3. Подключитесь с корпоративным логином и проверьте доступ к ресурсам.`
	frags := answerFragments(article)
	if len(frags) < 3 {
		t.Fatalf("expected at least 3 fragments, got %d: %+v", len(frags), frags)
	}
	for _, f := range frags {
		trimmed := strings.TrimSpace(f.Text)
		if trimmed == "1." || trimmed == "2." || trimmed == "3." || strings.HasSuffix(trimmed, " 2.") || strings.HasSuffix(trimmed, " 3.") {
			t.Fatalf("orphan numbered list tail detected in fragment: %q (all=%+v)", f.Text, frags)
		}
	}
}

func TestPrettySourceHidesManagedFilenames(t *testing.T) {
	managed := knowledge.Document{
		Filename: "kb-managed-123e4567-e89b-12d3-a456-426614174000.md",
		Title:    "Инструкция по справкам",
	}
	if got := prettySource(&managed); strings.Contains(got, "kb-managed-") || !strings.Contains(got, "Инструкция по справкам") {
		t.Fatalf("managed filename leaked or title missing in prettySource: %q", got)
	}
	managedNoTitle := knowledge.Document{
		Filename: "kb-managed-abcdef.md",
	}
	if got := prettySource(&managedNoTitle); strings.Contains(got, "kb-managed-") || got == "" {
		t.Fatalf("managed fallback leaked filename: %q", got)
	}
	staticDoc := knowledge.Document{
		Filename: "fa_study_certificate.md",
		Title:    "Справка об обучении",
	}
	if got := prettySource(&staticDoc); !strings.Contains(got, "fa_study_certificate.md") {
		t.Fatalf("static filename expected for compatibility: %q", got)
	}
}

func TestGenerateStructuredStripsMarkdownJSONFences(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+"```json\\n{\\\"ready\\\":true,\\\"fields\\\":[]}\\n```"+`"}}]}`)
	}))
	defer server.Close()
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("YANDEX_CA_FILE", "")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "false")

	target, _ := url.Parse(server.URL)
	base, _ := knowledge.Load(t.TempDir())
	a := New(base)
	origTransport := http.DefaultTransport
	http.DefaultTransport = rewriteHostTransport{target: target, base: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	out, used, err := a.GenerateStructured(context.Background(), "system", "user")
	if err != nil || !used {
		t.Fatalf("GenerateStructured failed on fenced JSON: used=%v err=%v", used, err)
	}
	if !json.Valid([]byte(out)) || !strings.Contains(out, `"ready":true`) {
		t.Fatalf("expected valid stripped JSON, got %q", out)
	}
}

func TestGenerateStructuredSanitizesRawNewlinesAndTrailingCommas(t *testing.T) {
	rawContent := "Ответ:\n```json\n{\n  \"title\": \"Гостевой Wi-Fi\",\n  \"content\": \"## Шаги\n1. Выберите FA-Guest.\n2. Введите код.\",\n}\n```"
	payload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": rawContent}, "finish_reason": "stop"}},
	})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("YANDEX_CA_FILE", "")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "false")

	target, _ := url.Parse(server.URL)
	base, _ := knowledge.Load(t.TempDir())
	a := New(base)
	origTransport := http.DefaultTransport
	http.DefaultTransport = rewriteHostTransport{target: target, base: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	out, used, err := a.GenerateStructured(context.Background(), "system", "user")
	if err != nil || !used {
		t.Fatalf("GenerateStructured failed on multiline JSON string: used=%v err=%v", used, err)
	}
	var parsed struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("sanitized JSON did not unmarshal: %v; out=%q", err, out)
	}
	if parsed.Title != "Гостевой Wi-Fi" || !strings.Contains(parsed.Content, "## Шаги\n1. Выберите FA-Guest.") {
		t.Fatalf("unexpected parsed fields: %+v", parsed)
	}
}

func TestSelectGroundedAnswerIgnoresSensitiveWordsInTrustedKB(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"supported\":true,\"step_ids\":[\"s1\"],\"handoff\":false}"}}]}`)
	}))
	defer server.Close()
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "false")

	target, _ := url.Parse(server.URL)
	origTransport := http.DefaultTransport
	http.DefaultTransport = rewriteHostTransport{target: target, base: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	base, _ := knowledge.Load(t.TempDir())
	a := New(base)
	// KB text contains "паспорт" and "оплата" (trusted corporate policy).
	doc := knowledge.Document{
		Filename:   "fa_study_certificate.md",
		Title:      "Справка об обучении",
		Department: "General",
		Content:    "Для получения справки предъявите паспорт в деканате. Оплата госпошлины не требуется.",
	}
	answer, used, steps := a.selectGroundedAnswerWithSteps(context.Background(), "Как получить справку об обучении в Финансовом университете?", &doc)
	if !used || calls.Load() == 0 || answer == nil || *answer == "" || len(steps) == 0 {
		t.Fatalf("expected trusted KB with sensitive words to be grounded via LLM: used=%v calls=%d answer=%v steps=%+v", used, calls.Load(), answer, steps)
	}
}

func TestYandexCATransportCachedAcrossRequests(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	_ = os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600)

	p1, _, _, err := loadYandexCertPool(caPath)
	if err != nil {
		t.Fatal(err)
	}
	p2, _, _, err := loadYandexCertPool(caPath)
	if err != nil {
		t.Fatal(err)
	}
	if p1 != p2 {
		t.Fatal("expected cached *x509.CertPool to be reused for unchanged YANDEX_CA_FILE")
	}
	// Touch modtime to verify cache invalidation on CA file update.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(caPath, future, future)
	p3, _, _, err := loadYandexCertPool(caPath)
	if err != nil {
		t.Fatal(err)
	}
	if p3 == p1 {
		t.Fatal("expected updated YANDEX_CA_FILE modtime to refresh cached cert pool")
	}
}

func TestHybridSearchReranksWithEmbeddingsAndFallsBackCleanly(t *testing.T) {
	dir := t.TempDir()
	base, err := knowledge.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Add("IT", "Инструкция по общим вопросам", []string{"доступ", "система"}, "Для восстановления доступа обратитесь в службу поддержки."); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Add("IT", "Корпоративный токен безопасности", []string{"доступ", "система"}, "Для перевыпуска электронного ключа Рутокен подайте заявку в ИТ-отдел."); err != nil {
		t.Fatal(err)
	}

	var embCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/foundationModels/v1/textEmbedding" {
			http.NotFound(w, r)
			return
		}
		embCalls.Add(1)
		var req struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		vec := []float64{0.1, 0.9, 0.0}
		if strings.Contains(req.Text, "Рутокен") || strings.Contains(req.Text, "USB-ключ") {
			vec = []float64{0.99, 0.05, 0.0}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": vec})
	}))
	defer server.Close()

	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "true")

	target, _ := url.Parse(server.URL)
	origTransport := http.DefaultTransport
	http.DefaultTransport = rewriteHostTransport{target: target, base: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	a := New(base)
	doc := a.findRelevantHybrid(context.Background(), base, "Нужен USB-ключ для доступа к системе", "IT")
	if doc == nil || !strings.Contains(doc.Title, "токен") {
		t.Fatalf("expected hybrid embeddings to boost token article, got doc=%+v", doc)
	}
	firstCalls := embCalls.Load()
	// Second query should reuse cached article embeddings (only 1 new call for query).
	_ = a.findRelevantHybrid(context.Background(), base, "Потерял USB-ключ для доступа к системе", "IT")
	if delta := embCalls.Load() - firstCalls; delta != 1 {
		t.Fatalf("expected article embeddings to be cached (delta=1 query call), got delta=%d", delta)
	}
}

func TestAnalyzePopulatesSafeAITrace(t *testing.T) {
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	dir := t.TempDir()
	base, err := knowledge.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Add("IT", "Подключение VPN", []string{"vpn", "подключение"}, "1. Установите OpenVPN клиент.\n2. Импортируйте профиль из портала."); err != nil {
		t.Fatal(err)
	}
	a := New(base)
	res := a.Analyze(context.Background(), "Меня зовут Иванов Иван Иванович, тел +7 999 111-22-33, помогите настроить VPN подключение")
	if res.Trace == nil {
		t.Fatal("expected Result.Trace to be populated")
	}
	if strings.Contains(res.Trace.MaskedInputPreview, "Иванов") || strings.Contains(res.Trace.MaskedInputPreview, "999") {
		t.Fatalf("raw PII leaked into AI trace preview: %q", res.Trace.MaskedInputPreview)
	}
	if res.Trace.PIIMaskedCount < 2 || len(res.Trace.PIIMaskedTypes) == 0 {
		t.Fatalf("expected PII stats in trace: %+v", res.Trace)
	}
	if res.Trace.SourceTitle == "" || len(res.Trace.RegulationSteps) == 0 {
		t.Fatalf("expected grounded source title and regulation steps in trace: %+v", res.Trace)
	}
}

func TestTenantQuotaDenialDoesNotLeakGlobalBudget(t *testing.T) {
	a := New(nil)
	a.budgetCount = 0
	// Calling hasGlobalBudget without consuming leaves budgetCount untouched.
	if !a.hasGlobalBudget() {
		t.Fatal("expected global budget available")
	}
	if a.budgetCount != 0 {
		t.Fatalf("hasGlobalBudget mutated budgetCount: %d", a.budgetCount)
	}
	// Simulate tenant permitGeneration returning false by testing budget accounting directly.
	if !a.consumeGlobalBudget() || a.budgetCount != 1 {
		t.Fatalf("expected consumeGlobalBudget to increment once, got %d", a.budgetCount)
	}
}

type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (r rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cp := req.Clone(req.Context())
	u := *req.URL
	u.Scheme = r.target.Scheme
	u.Host = r.target.Host
	cp.URL = &u
	cp.Host = r.target.Host
	return r.base.RoundTrip(cp)
}
