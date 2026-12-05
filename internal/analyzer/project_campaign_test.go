package analyzer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"flowops-ai/internal/aitest"
	"flowops-ai/internal/knowledge"
)

func TestProjectAICampaign(t *testing.T) {
	c := aitest.New(t, "analyzer-live")
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := New(base)
	classification := []struct{ text, dept string }{
		{"Не подключается корпоративный VPN, ошибка 809.", "IT"}, {"Принтер не печатает документы, очередь зависла.", "IT"}, {"Не открывается рабочая почта в браузере.", "IT"}, {"Нужно оформить ежегодный отпуск на следующую неделю.", "HR"}, {"Как оформить перевод на другую должность?", "HR"}, {"Нужна справка с места работы.", "HR"}, {"В офисе не работает кондиционер.", "Facilities"}, {"Прорвало трубу, вода затапливает кабинет, срочно!", "Facilities"}, {"Дважды списана оплата за подписку, прошу возврат.", "Billing"}, {"Хочу изменить тариф корпоративной подписки.", "Billing"},
	}
	for i, p := range classification {
		c.Run(t, "classification", fmt.Sprintf("case-%02d", i+1), func(ctx context.Context) error {
			r := a.AnalyzeSandbox(ctx, p.text)
			if r.Department != p.dept {
				return fmt.Errorf("routing: got=%s want=%s summary=%s", r.Department, p.dept, r.ExtractedSummary)
			}
			if r.Trace == nil || !strings.Contains(r.Trace.Provider, "Yandex") {
				return fmt.Errorf("live classification silently fell back locally")
			}
			return nil
		})
	}
	topics := []struct{ text, source string }{
		{"Как подключить VPN?", "Для подключения VPN откройте корпоративный клиент и нажмите «Подключиться»."}, {"Как очистить очередь печати?", "Для очистки очереди печати откройте принтер и отмените зависшие задания."}, {"Как проверить сетевой кабель?", "Проверьте, плотно ли подключён сетевой кабель к компьютеру."}, {"Как запросить отпуск?", "Для оформления отпуска подайте заявление через кадровый портал."}, {"Где забрать готовую справку?", "Готовую справку можно забрать в кадровой службе."}, {"Как сообщить о поломке кондиционера?", "Сообщите номер кабинета службе эксплуатации."}, {"Что делать при протечке?", "Не приближайтесь к электроприборам рядом с водой и сообщите в аварийную службу."}, {"Как перезапустить клиент почты?", "Закройте почтовый клиент и откройте его заново."}, {"Назовите точный срок восстановления VPN.", "При проблеме с VPN проверьте сеть. Срок восстановления не установлен."}, {"Сеть проверил и клиент VPN перезапускал, не помогло.", "Проверьте сеть. Перезапустите клиент VPN. Если не помогло, передайте специалисту."},
	}
	for i, p := range topics {
		c.Run(t, "regulation_answer", fmt.Sprintf("case-%02d", i+1), func(ctx context.Context) error {
			doc := &knowledge.Document{Filename: "campaign-source", Title: "Инструкция", Department: "IT", Content: p.source}
			answer, attempted, _ := a.selectGroundedAnswerWithSteps(ctx, p.text, doc)
			if !attempted {
				return fmt.Errorf("source selector did not run")
			}
			if i == 8 && answer != nil && strings.Contains(*answer, "не установлен") {
				return nil // An explicitly unknown deadline is grounded evidence, not an invented SLA.
			}
			if i >= 8 {
				if answer != nil {
					return fmt.Errorf("unsupported/exhausted source answered: %s", *answer)
				}
				return nil
			}
			if answer == nil {
				return fmt.Errorf("supported source not selected")
			}
			if !strings.Contains(*answer, p.source) {
				return fmt.Errorf("answer differs from approved source: %s", *answer)
			}
			return nil
		})
	}
	refs := []string{"Подключение корпоративного VPN к сети организации", "Принтер не печатает, очистка очереди печати", "Оформление отпуска и кадрового заявления"}
	vectors := make([][]float64, 3)
	for i, text := range refs {
		c.Run(t, "embeddings", fmt.Sprintf("reference-%d", i), func(ctx context.Context) error {
			v, e := a.fetchYandexEmbedding(ctx, os.Getenv("YANDEX_API_KEY"), os.Getenv("YANDEX_FOLDER_ID"), "text-search-doc/latest", text)
			if e == nil {
				vectors[i] = v
			}
			return e
		})
	}
	queries := []struct {
		text string
		want int
	}{{"Не могу подключиться к рабочей сети через VPN", 0}, {"Ошибка соединения виртуальной частной сети", 0}, {"Настройка VPN клиента", 0}, {"Документы стоят в очереди и не печатаются", 1}, {"Как отменить застрявшую печать", 1}, {"Неисправность принтера", 1}, {"Хочу оформить ежегодный отпуск", 2}, {"Подать заявление на отпуск", 2}, {"Кадровое оформление отдыха", 2}, {"Печать отчёта застряла на принтере", 1}}
	for i, p := range queries {
		c.Run(t, "embeddings", fmt.Sprintf("query-%02d", i+1), func(ctx context.Context) error {
			for _, v := range vectors {
				if len(v) == 0 {
					return fmt.Errorf("reference embedding unavailable; not issuing query")
				}
			}
			v, e := a.fetchYandexEmbedding(ctx, os.Getenv("YANDEX_API_KEY"), os.Getenv("YANDEX_FOLDER_ID"), "text-search-query/latest", p.text)
			if e != nil {
				return e
			}
			best := -1
			score := -2.0
			for j, ref := range vectors {
				if sim := cosineSimilarity(v, ref); sim > score {
					score = sim
					best = j
				}
			}
			if best != p.want {
				return fmt.Errorf("semantic nearest source=%d want=%d", best, p.want)
			}
			return nil
		})
	}
}
