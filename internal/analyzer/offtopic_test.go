package analyzer

import (
	"context"
	"strings"
	"testing"

	"flowops-ai/internal/settings"
)

func TestCheckOffTopicDetectsGeneralChatGPTAbuseWithoutSupportFalsePositives(t *testing.T) {
	offTopicSamples := []string{
		"Напиши реферат по истории России на 5 страниц",
		"Сделай мне эссе по философии о смысле бытия",
		"Напиши код на python для сортировки пузырьком",
		"Реши задачу по математике: найди интеграл от sin(x)",
		"Переведи этот текст на английский язык: сегодня хорошая погода",
		"Придумай анекдот про студентов",
		"Write an essay about climate change",
		"Write a python script to scrape websites",
	}
	for _, sample := range offTopicSamples {
		if blocked, reason := CheckOffTopic(sample); !blocked || reason == "" {
			t.Fatalf("expected off-topic sample %q to be blocked", sample)
		}
	}

	legitimateSupportSamples := []string{
		"Не работает проектор в аудитории Д103",
		"Нужна справка об обучении для деканата",
		"Не подключается к FA-WiFi на ноутбуке, ошибка авторизации",
		"Помогите установить Python в компьютерном классе 405, не хватает прав доступа",
		"Ошибка кода 809 при подключении к корпоративному VPN",
		"Сломался принтер на кафедре, зажевало бумагу",
		"Забыл пароль от личного кабинета и Moodle",
		"Пропуск не срабатывает на турникете главного корпуса",
	}
	for _, sample := range legitimateSupportSamples {
		if blocked, reason := CheckOffTopic(sample); blocked {
			t.Fatalf("legitimate support ticket %q was falsely flagged off-topic (%s)", sample, reason)
		}
	}
}

func TestAnalyzerOffTopicSkipsRAGAndExternalLLMWhilePreservingPIIMasking(t *testing.T) {
	llmCalls := 0
	answerGenCalls := 0

	a := New(nil)
	a.providerLoader = func() []approvedProvider {
		return []approvedProvider{{
			name:  "Yandex AI Studio",
			model: func() string { return "gpt://test/aliceai-llm" },
			analyze: func(context.Context, string, settings.BuilderConfig) (Result, error) {
				llmCalls++
				return Result{Department: "IT", Priority: "medium"}, nil
			},
		}}
	}
	a.answerGenerator = func(context.Context, string, string) (string, bool, error) {
		answerGenCalls++
		return "generated", true, nil
	}

	// Include PII (phone) inside an off-topic request to verify PII masking runs first.
	res := a.AnalyzeWithSender(context.Background(), "Напиши мне реферат по экономике, мой телефон +7 (999) 123-45-67", "tg:12345")
	if llmCalls != 0 {
		t.Fatalf("expected 0 external LLM calls for off-topic request, got %d", llmCalls)
	}
	if answerGenCalls != 0 {
		t.Fatalf("expected 0 RAG/answer generator calls for off-topic request, got %d", answerGenCalls)
	}
	if res.AnswerSource != "off_topic_guard" {
		t.Fatalf("expected AnswerSource=off_topic_guard, got %q", res.AnswerSource)
	}
	if res.RAGAnswer == nil || !strings.Contains(*res.RAGAnswer, "службы поддержки") {
		t.Fatalf("expected polite refusal template, got %v", res.RAGAnswer)
	}
	if res.PIIMaskedCount == 0 {
		t.Fatal("expected PII masking to run before off-topic guard")
	}
	if res.Trace == nil || strings.Contains(res.Trace.MaskedInputPreview, "999") {
		t.Fatalf("expected masked preview without raw phone, got %+v", res.Trace)
	}
}
