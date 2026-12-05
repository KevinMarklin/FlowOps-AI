package incidents

import "testing"

func TestConservativeGroups(t *testing.T) {
	reports := []Report{{1, "IT", "Не работает сервер Moodle ошибка 503", "a"}, {2, "IT", "Сервер Moodle не работает ошибка 503", "b"}, {3, "IT", "Ошибка 503 сервер Moodle не работает", "b"}, {4, "IT", "Ошибка 504 сервер Moodle не работает", "c"}, {5, "HR", "Ошибка 503 сервер Moodle не работает", "d"}}
	got := Detect(reports)
	if len(got) != 1 || len(got[0].TicketIDs) != 3 || got[0].Requesters != 2 {
		t.Fatalf("unexpected groups: %+v", got)
	}
	if Score("принтер в аудитории 3 не работает", "принтер в аудитории 4 не работает") != 0 {
		t.Fatal("different locations merged")
	}
	if Score("нужна помощь", "нужна помощь") != 0 {
		t.Fatal("generic text matched")
	}
}
