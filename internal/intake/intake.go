// Package intake validates and preserves clarification context.
// Evaluate is a legacy reference planner; production questions come from the model.
// Every value remains untrusted requester data, never a routing instruction.
package intake

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"flowops-ai/internal/security"
)

type Answer struct {
	Key      string `json:"key"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type Details struct {
	Answers  []Answer `json:"answers,omitempty"`
	Location string   `json:"location,omitempty"`
	Service  string   `json:"service,omitempty"`
	Symptom  string   `json:"symptom,omitempty"`
	Impact   string   `json:"impact,omitempty"`
	Tried    string   `json:"tried,omitempty"`
	Skip     bool     `json:"skip,omitempty"`
}
type Field struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
}
type Plan struct {
	Source string  `json:"source,omitempty"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Fields []Field `json:"fields"`
	Ready  bool    `json:"ready"`
}

var fields = map[string]Field{
	"location": {"location", "Где нужна помощь?", "Корпус и аудитория или рабочее место. Если неизвестно, так и напишите."},
	"service":  {"service", "В какой сервис не получается войти?", "Название сервиса или адрес сайта. Пароль и коды доступа не присылайте."},
	"symptom":  {"symptom", "Что именно происходит?", "Например: проектор включён, но нет изображения; или текст ошибки входа."},
	"impact":   {"impact", "Как проблема влияет на работу?", "Занятие уже идёт, начнётся позже или работа пока может продолжаться."},
	"tried":    {"tried", "Что уже проверили?", "Коротко опишите проверки или напишите «Пока ничего»."},
}

func Value(d Details, key string) string {
	for _, answer := range d.Answers {
		if answer.Key == key {
			return answer.Answer
		}
	}
	switch key {
	case "location":
		return d.Location
	case "service":
		return d.Service
	case "symptom":
		return d.Symptom
	case "impact":
		return d.Impact
	case "tried":
		return d.Tried
	}
	return ""
}
func Set(d *Details, key, value string) {
	value = strings.TrimSpace(value)
	switch key {
	case "location":
		d.Location = value
	case "service":
		d.Service = value
	case "symptom":
		d.Symptom = value
	case "impact":
		d.Impact = value
	case "tried":
		d.Tried = value
	}
}

// SetAnswer preserves the model's actual question together with its answer.
func SetAnswer(d *Details, field Field, value string) {
	if !strings.HasPrefix(field.Key, "ai_") {
		Set(d, field.Key, value)
		return
	}
	value = strings.TrimSpace(value)
	for i := range d.Answers {
		if d.Answers[i].Key == field.Key {
			d.Answers[i].Answer = value
			return
		}
	}
	d.Answers = append(d.Answers, Answer{Key: field.Key, Question: field.Label, Answer: value})
}

var dynamicQuestionKey = regexp.MustCompile(`^ai_[a-f0-9]{16}$`)

func Validate(message string, d Details) error {
	if strings.TrimSpace(message) == "" || len(message) > security.MaxTicketBytes {
		return fmt.Errorf("Опишите проблему в пределах допустимого объёма.")
	}
	if len(d.Answers) > 20 {
		return fmt.Errorf("Допустимо не более 20 ответов на уточнения.")
	}
	seen := map[string]bool{}
	for _, answer := range d.Answers {
		if !dynamicQuestionKey.MatchString(answer.Key) || seen[answer.Key] || strings.TrimSpace(answer.Question) == "" || utf8.RuneCountInString(answer.Question) > 160 || utf8.RuneCountInString(answer.Answer) > 300 || !utf8.ValidString(answer.Question+answer.Answer) || strings.ContainsAny(answer.Question+answer.Answer, "\r\n\x00") {
			return fmt.Errorf("Некорректный ответ на уточняющий вопрос.")
		}
		seen[answer.Key] = true
		if security.CheckPromptInput(answer.Question+" "+answer.Answer, 1800) != "" {
			return fmt.Errorf("Ответ требует ручной проверки. Отправьте обращение без уточнений.")
		}
	}
	for _, k := range []string{"location", "service", "symptom", "impact", "tried"} {
		v := Value(d, k)
		if !utf8.ValidString(v) || utf8.RuneCountInString(v) > 300 || strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("Каждый ответ должен занимать одну строку до 300 символов.")
		}
		if security.CheckPromptInput(v, 1200) != "" {
			return fmt.Errorf("Ответ требует ручной проверки. Отправьте обращение без уточнений.")
		}
	}
	return nil
}

var impactEvidence = regexp.MustCompile(`(?i)(?:через\s+[0-9]{1,3}\s+минут[а-я]*|(?:занятие|пара)\s+уже\s+ид[её]т)`)
var service1CEvidence = regexp.MustCompile(`(?i)(?:^|[^0-9a-zа-яё])1[сc](?:[^0-9a-zа-яё]|$)`)
var errorEvidence = regexp.MustCompile(`(?i)ошибк[а-яё]*\s*[:№#]?\s*(?:[a-z]{1,16}[-_][a-z0-9_-]*[0-9][a-z0-9_-]*|[a-z]{1,12}[0-9][a-z0-9_-]*|[0-9][0-9a-z_-]{1,24})`)
var triedEvidence = regexp.MustCompile(`(?i)(?:перезапуск|перезагрузк[ау]|провер[к][ау])\s+(?:уже\s+)?(?:выполнил[аи]?|сделал[аи]?|пров[её]л[аи]?)`)
var workplaceEvidence = regexp.MustCompile(`(?i)(?:кабинет|офис|рабочее место|аудитория)\s*[№#]?\s*[0-9][0-9а-яa-z-]{0,11}`)
var locationEvidence = regexp.MustCompile(`(?i)корпус\s+[^,;\n]{1,60}[,;]?\s+ауд(?:итория|\.)?\s*[0-9а-яa-z-]{1,12}`)

// Reuse explicit facts; do not invent a location, service or urgency.
func explicitDetails(message string, d Details) Details {
	lower := strings.ToLower(message)
	if d.Location == "" {
		d.Location = locationEvidence.FindString(message)
		if d.Location == "" {
			d.Location = workplaceEvidence.FindString(message)
		}
	}
	if d.Impact == "" {
		d.Impact = impactEvidence.FindString(message)
	}
	if d.Service == "" {
		for _, name := range []string{"личный кабинет", "образовательный портал", "корпоративная почта", "корпоративной почте", "корпоративную почту", "vpn", "lk.fa.ru", "org.fa.ru", "itsm.fa.ru"} {
			if strings.Contains(lower, name) {
				d.Service = name
				break
			}
		}
	}
	if d.Service == "" && service1CEvidence.MatchString(message) {
		d.Service = "1С"
	}
	if d.Symptom == "" {
		d.Symptom = errorEvidence.FindString(message)
	}
	if d.Symptom == "" {
		for _, symptom := range []string{"не показывает изображение", "нет изображения", "не включается", "неверный пароль", "доступ запрещён", "доступ запрещен", "не печатает", "зажевал бумагу", "замята бумага"} {
			if strings.Contains(lower, symptom) {
				d.Symptom = symptom
				break
			}
		}
	}
	if d.Tried == "" {
		d.Tried = triedEvidence.FindString(message)
	}
	if d.Tried == "" {
		for _, step := range []string{"перезапуск не помог", "перезагрузка не помогла", "пока ничего", "ничего не пробовал", "перезапускал", "перезагружал", "перезапустил", "перезагрузил", "переустановил", "сеть проверил", "проверил подключение"} {
			if strings.Contains(lower, step) {
				d.Tried = step
				break
			}
		}
	}
	return d
}

// KnownDetails merges only facts explicitly present in the request with supplied answers.
// Callers can suppress already answered questions without asking a model to infer facts.
func KnownDetails(message string, d Details) Details { return explicitDetails(message, d) }

func Evaluate(message string, d Details) Plan {
	d = explicitDetails(message, d)
	text := strings.ToLower(message)
	p := Plan{Kind: "general", Title: "Обращение готово к отправке", Fields: []Field{}, Ready: true}
	var keys []string
	switch {
	case contains(text, "проектор", "компьютер в аудитории", "оборудование в аудитории", "экран в аудитории"):
		p.Kind = "classroom"
		p.Title = "Помощь в аудитории"
		keys = []string{"location", "symptom", "impact", "tried"}
	case contains(text, "не могу войти", "не получается войти", "не могу зайти", "не удаётся войти", "не удается войти", "восстановить пароль", "забыл пароль", "не могу авторизоваться", "не получается авторизоваться", "не удаётся авторизоваться", "не удается авторизоваться"):
		p.Kind = "access"
		p.Title = "Доступ к сервису"
		keys = []string{"service", "symptom", "tried"}
	case contains(text, "vpn") && contains(text, "не могу подключиться", "не подключается", "не работает", "ошибка"):
		p.Kind = "connection"
		p.Title = "Подключение к VPN"
		keys = []string{"symptom", "tried"}
	case contains(text, "принтер", "ноутбук") && contains(text, "не печатает", "не включается", "не работает", "ошибка", "замята бумага", "зажевал бумагу"):
		p.Kind = "workplace"
		p.Title = "Помощь с рабочим оборудованием"
		keys = []string{"location", "symptom", "tried"}
	case containsExact(text, "помогите", "помогите пожалуйста", "нужна помощь", "нужна помощь пожалуйста"):
		p.Title = "Опишите проблему"
		keys = []string{"symptom"}
	}
	if d.Skip {
		return p
	}
	for _, k := range keys {
		if strings.TrimSpace(Value(d, k)) == "" {
			p.Fields = append(p.Fields, fields[k])
		}
	}
	p.Ready = len(p.Fields) == 0
	return p
}

// Vague help is recognized only as a complete request, never inside a FAQ.
func containsExact(text string, phrases ...string) bool {
	text = strings.Trim(text, " \t\r\n.,!?…:;")
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, ",", " ")), " ")
	for _, phrase := range phrases {
		if text == phrase {
			return true
		}
	}
	return false
}
func contains(text string, words ...string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// Compose stores context in the existing ticket text, so it survives restarts,
// appears in every channel and exports without a second, divergent data store.
func Compose(message string, d Details) string {
	d = explicitDetails(message, d)
	var b strings.Builder
	b.WriteString(strings.TrimSpace(message))
	var lines []string
	for _, k := range []string{"location", "service", "symptom", "impact", "tried"} {
		if v := strings.TrimSpace(Value(d, k)); v != "" {
			lines = append(lines, fields[k].Label+" "+v)
		}
	}
	for _, answer := range d.Answers {
		if strings.TrimSpace(answer.Answer) != "" {
			lines = append(lines, answer.Question+" "+answer.Answer)
		}
	}
	if len(lines) > 0 {
		b.WriteString("\n\nУточнения заявителя:\n")
		b.WriteString(strings.Join(lines, "\n"))
	}
	if d.Skip {
		b.WriteString("\nУточнения пропущены: специалисту может потребоваться дополнительная информация.")
	}
	return b.String()
}

// EvaluateWithLimit applies an organization-wide question budget. A negative
// limit preserves legacy behavior; zero asks no additional questions.
func EvaluateWithLimit(message string, details Details, limit int) Plan {
	plan := Evaluate(message, details)
	if limit < 0 || plan.Ready {
		return plan
	}
	answered := 0
	for _, value := range []string{details.Location, details.Service, details.Symptom, details.Impact, details.Tried} {
		if strings.TrimSpace(value) != "" {
			answered++
		}
	}
	remaining := limit - answered
	if remaining <= 0 {
		plan.Fields = []Field{}
		plan.Ready = true
		return plan
	}
	if len(plan.Fields) > remaining {
		plan.Fields = plan.Fields[:remaining]
	}
	return plan
}
