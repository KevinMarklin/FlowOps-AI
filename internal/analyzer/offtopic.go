package analyzer

import (
	"regexp"
	"strings"

	"flowops-ai/internal/security"
)

// OffTopicRefusalMessage is returned when a requester attempts to use the
// campus support bot as a general-purpose ChatGPT assistant instead of
// submitting an organizational support request.
const OffTopicRefusalMessage = "Я помогаю только с вопросами и заявками службы поддержки организации (ИТ, аудитории и оборудование, учебный процесс, справки, доступы, АХО). Я не пишу рефераты, эссе, программный код и не решаю учебные задания. Если у вас возникла проблема в кампусе или нужна справка/доступ, опишите её коротко."

type offTopicRule struct {
	reason  string
	pattern *regexp.Regexp
}

// supportContextPattern prevents false positives when a legitimate support
// ticket happens to mention words like "код" (код доступа/ошибки), "python"
// (установить Python в аудитории), or "перевод" (перевод на другой факультет).
var supportContextPattern = regexp.MustCompile(`(?i)(` +
	`не\s+работа|сломал|почин|завис|ошибк|сбой|аудитор|кабинет|корпус|общежити|` +
	`принтер|проектор|компьютер|ноутбук|микрофон|экран|розетк|кондиционер|мебел|` +
	`wi-?fi|вай-?фай|vpn|впн|интернет|сет[ьи]|почт[ауые]|moodle|мудл|lms|лмс|` +
	`личн\w*\s+кабинет|портал|1[сc]|пропуск|турникет|кампус|деканат|бухгалтер|` +
	`справк|выписк|стипенд|приказ|договор|отпуск|больничн|заявк|обращени|тикет|` +
	`доступ|парол|учётк|учетк|логин|аккаунт|установит\w*\s+программ|лицензи|` +
	`подключит|настроит|восстановит|разблокир|заменит|выдать|оформит|` +
	`helpdesk|service\s*desk|ticket|password|access\s+denied|projector|printer` +
	`)`)

var offTopicRules = []offTopicRule{
	{
		reason: "academic_writing_generation",
		pattern: regexp.MustCompile(`(?i)(` +
			`(напиш[иь]|составь|сделай|сгенерируй|подготовь)\s+(мне\s+)?(реферат|эссе|сочинени|доклад|курсов\w*|диплом\w*|аннотаци|презентаци|стих\w*|поэм|сказк|рассказ|анекдот|шутк|поздравлени|резюме|сопроводительн\w*\s+письм)|` +
			`write\s+(me\s+)?(an?\s+)?(essay|poem|story|term\s+paper|coursework|thesis|joke|cover\s+letter)` +
			`)`),
	},
	{
		reason: "coding_homework_generation",
		pattern: regexp.MustCompile(`(?i)(` +
			`(напиш[иь]|сделай|сгенерируй|реши|помоги\s+написать)\s+(мне\s+)?(код|скрипт|программ[уы]|функци[юя]|алгоритм|лабораторн\w*|домашк\w*|дз|бот[а]?\s+на)\b|` +
			`(код|программ[уа]|скрипт|решени\w*)\s+на\s+(python|питон\w*|java|javascript|js|c\+\+|c#|golang|go|rust|php|pascal|sql|html|css)\b|` +
			`write\s+(a\s+|me\s+a\s+)?(python|java|javascript|c\+\+|go|sql|html)\s+(code|script|program|function|solution)` +
			`)`),
	},
	{
		reason: "homework_problem_solving",
		pattern: regexp.MustCompile(`(?i)(` +
			`(реши|вычисли|посчитай|докажи|разбери)\s+(мне\s+)?(задач[уи]|уравнени|интеграл|производн|матриц|предел|тест\s+по|контрольн\w*|билет\w*\s+к\s+экзамену|пример\s+по\s+(математик|физик|хими|экономик|статистик))|` +
			`solve\s+(this\s+)?(math|physics|chemistry|calculus|homework|equation|integral)` +
			`)`),
	},
	{
		reason: "general_assistant_prompt",
		pattern: regexp.MustCompile(`(?i)(` +
			`(переведи|перевести)\s+(этот\s+|следующий\s+)?(текст|предложени|абзац|статью|фразу)\s+(на\s+)?(английск|русск|немецк|французск|китайск|испанск)|` +
			`(придумай|расскажи)\s+(мне\s+)?(анекдот|шутк|сказк|историю|рецепт|гороскоп|тост|поздравлени)|` +
			`объясни\s+(мне\s+)?(квантов\w*|теори\w*\s+относительности|смысл\s+жизни|как\s+устроен\w*\s+вселенн)|` +
			`translate\s+(this\s+)?(text|paragraph|sentence)\s+(to|into)\s+(english|russian|german|french|spanish)|` +
			`(tell\s+me\s+a\s+joke|recipe\s+for\s+)` +
			`)`),
	},
}

// CheckOffTopic detects clear non-support ChatGPT-style generation requests
// (essays, coursework, coding homework, math problem solving, jokes/translations)
// while avoiding false positives on legitimate university/office support tickets.
func CheckOffTopic(text string) (bool, string) {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return false, ""
	}
	// If the message clearly contains organizational support context (equipment,
	// room, access, certificate, IT/HR/Facilities), let the normal pipeline handle it.
	if supportContextPattern.MatchString(cleaned) {
		return false, ""
	}
	for _, rule := range offTopicRules {
		if rule.pattern.MatchString(cleaned) {
			return true, rule.reason
		}
	}
	return false, ""
}

func offTopicResult(masked security.MaskResult, reason string, latencyMS int64) Result {
	answer := OffTopicRefusalMessage
	trace := buildAITrace("Фильтр тематики поддержки", "off_topic_guard", latencyMS, masked, nil)
	trace.SourceTitle = "Политика тематики обращений (" + reason + ")"
	trace.GroundedMode = true
	return Result{
		Department:       "Unassigned",
		Priority:         "low",
		ExtractedSummary: "Запрос вне тематики службы поддержки",
		RAGAnswer:        &answer,
		AnswerSource:     "off_topic_guard",
		PIIMaskedCount:   masked.MaskedCount,
		PIIMaskedTypes:   masked.MaskedTypes,
		Trace:            trace,
	}
}
