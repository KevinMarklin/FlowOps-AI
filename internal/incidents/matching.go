// Package incidents proposes related reports; it never equates similarity with a confirmed outage.
package incidents

import (
	"sort"
	"strings"
	"unicode"
)

type Report struct {
	ID         int    `json:"id"`
	Department string `json:"department"`
	Text       string `json:"text"`
	Requester  string `json:"-"`
}
type Candidate struct {
	Department string `json:"department"`
	Example    string `json:"example"`
	TicketIDs  []int  `json:"ticket_ids"`
	Requesters int    `json:"requesters"`
	Method     string `json:"method"`
}

var stop = map[string]bool{"не": true, "и": true, "в": true, "на": true, "с": true, "по": true, "у": true, "из": true, "для": true, "при": true, "это": true, "как": true, "что": true, "меня": true, "пожалуйста": true, "помогите": true, "the": true, "a": true, "is": true, "to": true}

func tokens(text string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ReplaceAll(strings.ToLower(text), "ё", "е"), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(word)) >= 2 && !stop[word] {
			out[word] = true
		}
	}
	return out
}
func numbers(text string) string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsDigit(r) })
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// Score preserves numbers/error identifiers and compares full tokens, without synonym guesses or stemming.
func Score(a, b string) float64 {
	if numbers(a) != numbers(b) {
		return 0
	}
	x, y := tokens(a), tokens(b)
	if len(x) < 3 || len(y) < 3 {
		return 0
	}
	common := 0
	for word := range x {
		if y[word] {
			common++
		}
	}
	return float64(common) / float64(len(x)+len(y)-common)
}
func Detect(reports []Report) []Candidate {
	out := []Candidate{}
	used := map[int]bool{}
	sort.Slice(reports, func(i, j int) bool { return reports[i].ID < reports[j].ID })
	for _, seed := range reports {
		if used[seed.ID] {
			continue
		}
		group := []Report{seed}
		for _, r := range reports {
			if r.ID > seed.ID && !used[r.ID] && r.Department == seed.Department && Score(seed.Text, r.Text) >= .7 {
				group = append(group, r)
			}
		}
		if len(group) < 3 {
			continue
		}
		c := Candidate{Department: seed.Department, Example: seed.Text, TicketIDs: []int{}, Method: "Совпадение слов ≥70%, одинаковые числовые идентификаторы; требует подтверждения специалистом"}
		people := map[string]bool{}
		for _, r := range group {
			used[r.ID] = true
			c.TicketIDs = append(c.TicketIDs, r.ID)
			if r.Requester != "" {
				people[r.Requester] = true
			}
		}
		c.Requesters = len(people)
		out = append(out, c)
	}
	return out
}
