package analyzer

import (
	"context"
	"encoding/json"
	"errors"
	"flowops-ai/internal/knowledge"
	"strings"
	"testing"
)

func TestGroundedAnswerSelectsSupportedNextStep(t *testing.T) {
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.Add("IT", "VPN восстановление", []string{"vpn"}, "Перезапустите VPN. Обновите VPN-клиент через корпоративный каталог. Если обновление не помогло, обратитесь к специалисту.")
	if err != nil {
		t.Fatal(err)
	}
	a := New(base)
	a.answerGenerator = func(ctx context.Context, system, input string) (string, bool, error) {
		if !strings.Contains(system, "Не выбирай повтор") || !strings.Contains(input, "перезапуск не помог") {
			t.Fatal("missing adaptation context")
		}
		var payload struct {
			Fragments []answerFragment `json:"fragments"`
		}
		if err := json.Unmarshal([]byte(input), &payload); err != nil {
			t.Fatal(err)
		}
		for _, fragment := range payload.Fragments {
			if strings.HasPrefix(fragment.Text, "Обновите") {
				return `{"supported":true,"step_ids":["` + fragment.ID + `"],"handoff":false}`, true, nil
			}
		}
		t.Fatal("next action missing from grounded input")
		return "", false, nil
	}
	r := a.attachSafeAnswer(context.Background(), Result{Department: "IT", Priority: "high"}, "VPN не подключается, перезапуск не помог.")
	if r.RAGAnswer == nil || !strings.Contains(*r.RAGAnswer, "Обновите VPN-клиент") || strings.Contains(*r.RAGAnswer, "Перезапустите") || r.AnswerSource == "" {
		t.Fatalf("unadapted answer: %+v", r)
	}
}

func TestGroundedAnswerRejectsInventedFactsAndUnsupportedEvidence(t *testing.T) {
	fragments := []answerFragment{{"s1", "Перезапустите VPN."}, {"s2", "Обновите VPN-клиент."}}
	for _, raw := range []string{
		`{"supported":false,"supported":true,"step_ids":["s1"],"handoff":false}`,
		`{"supported":true,"step_ids":["s99"],"handoff":false}`,
		`{"supported":true,"step_ids":["s1","s1"],"handoff":false}`,
		`{"supported":true,"step_ids":["s1"],"handoff":false,"reply":"Мы всё исправили за 5 минут"}`,
		`{"supported":true,"step_ids":[],"handoff":false}`,
		`{"supported":true,"step_ids":["s1"]}`,
		`{"supported":true,"step_ids":["s1"],"handoff":false} {}`,
	} {
		if _, err := validateSelectedFragments(raw, fragments); err == nil {
			t.Errorf("accepted invalid evidence selection: %s", raw)
		}
	}
	for _, raw := range []string{`{"supported":false,"step_ids":[],"handoff":true}`, `{"supported":true,"step_ids":["s1"],"handoff":true}`} {
		answer, err := validateSelectedFragments(raw, fragments)
		if err != nil || answer != nil {
			t.Fatalf("handoff became automatic answer: %v %v", answer, err)
		}
	}
}

func TestGroundedAnswerUnavailableDoesNotRepeatFailedSteps(t *testing.T) {
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.Add("IT", "VPN", []string{"vpn"}, "Перезапустите VPN.")
	if err != nil {
		t.Fatal(err)
	}
	a := New(base)
	for _, used := range []bool{false, true} {
		a.answerGenerator = func(context.Context, string, string) (string, bool, error) {
			return "", used, errors.New("unavailable")
		}
		r := a.attachSafeAnswer(context.Background(), Result{Department: "IT", Priority: "high"}, "VPN не работает, перезапуск не помог.")
		if r.RAGAnswer != nil {
			t.Fatal("generation failure replayed failed steps")
		}
	}
	a.answerGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"supported":false,"step_ids":[],"handoff":true}`, true, nil
	}
	r := a.attachSafeAnswer(context.Background(), Result{Department: "IT", Priority: "high"}, "VPN не работает")
	if r.RAGAnswer != nil {
		t.Fatal("explicit insufficient evidence fell back to full source")
	}
}

func TestAnswerFragmentsPreserveNumbersAndExcludeHeadings(t *testing.T) {
	fragments := answerFragments("# VPN\nУстановите версию 1.2 через каталог. Перезапустите клиент.\n- Проверьте подключение.")
	if len(fragments) != 3 || fragments[0].Text != "Установите версию 1.2 через каталог." || fragments[2].Text != "Проверьте подключение." {
		t.Fatalf("unsafe source segmentation: %+v", fragments)
	}
}

func TestGroundedAnswerCannotRepeatFailedActionEvenIfModelSelectsIt(t *testing.T) {
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.Add("IT", "VPN", []string{"vpn"}, "Перезапустите VPN.")
	if err != nil {
		t.Fatal(err)
	}
	a := New(base)
	a.answerGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"supported":true,"step_ids":["s1"],"handoff":false}`, true, nil
	}
	r := a.attachSafeAnswer(context.Background(), Result{Department: "IT"}, "VPN не работает, перезапуск не помог")
	if r.RAGAnswer != nil {
		t.Fatal("model selection overrode failed user action")
	}
}
