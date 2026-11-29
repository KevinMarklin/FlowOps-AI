package security

import (
	"regexp"
	"strings"
)

type MaskResult struct {
	MaskedText   string            `json:"masked_text"`
	Replacements map[string]string `json:"-"`
	MaskedCount  int               `json:"pii_masked_count"`
	MaskedTypes  []string          `json:"pii_masked_types"`
	TokenTypes   []string          `json:"-"`
}

type piiPattern struct {
	tokenType string
	display   string
	pattern   *regexp.Regexp
	valueSlot int
}

var piiPatterns = []piiPattern{
	{tokenType: "ACCOUNT", display: "Расчётный счёт", pattern: regexp.MustCompile(`(^|[^\d])(\d{20})([^\d]|$)`), valueSlot: 2},
	{tokenType: "EMAIL", display: "Email", pattern: regexp.MustCompile(`(?i)(^|[^\w.+%\-])([a-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~\-]+@[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?)+)`), valueSlot: 2},
	{tokenType: "SNILS", display: "СНИЛС", pattern: regexp.MustCompile(`(^|[^\d])(\d{3}-\d{3}-\d{3}\s?\d{2})([^\d]|$)`), valueSlot: 2},
	{tokenType: "SNILS", display: "СНИЛС", pattern: regexp.MustCompile(`(?i)(снилс[^\d]{0,12})(\d{11})([^\d]|$)`), valueSlot: 2},
	{tokenType: "CARD", display: "Банковская карта", pattern: regexp.MustCompile(`(^|[^\d])((?:\d[ -]?){15}\d)([^\d]|$)`), valueSlot: 2},
	{tokenType: "PASSPORT", display: "Паспорт", pattern: regexp.MustCompile(`(?i)(паспорт[^\d]{0,12})(\d{4}[ -]?\d{6})([^\d]|$)`), valueSlot: 2},
	{tokenType: "PASSPORT", display: "Паспорт", pattern: regexp.MustCompile(`(^|[^\d])((?:\d{4}[ -]\d{6}))([^\d]|$)`), valueSlot: 2},
	{tokenType: "PHONE", display: "Телефон", pattern: regexp.MustCompile(`(^|[^\d])((?:\+7|7|8)[\s()\-]*\d(?:[\s()\-]*\d){9})([^\d]|$)`), valueSlot: 2},
	{tokenType: "PERSON", display: "ФИО", pattern: regexp.MustCompile(`(^|[^\p{L}])([А-ЯЁ][а-яё]+(?:(?:ов|ев|ин|ын)(?:а|у|ым|е|ой|ую)?|(?:ск|цк)(?:ий|ого|ому|им|ом|ая|ой|ую))\s+[А-ЯЁ][а-яё]+\s+[А-ЯЁ][а-яё]*(?:(?:ович|евич|ич)(?:а|у|ем|е)?|(?:овн|евн|ичн)(?:а|ы|е|у|ой|ою)))([^а-яёА-ЯЁ]|$)`), valueSlot: 2},
	{tokenType: "PERSON", display: "ФИО", pattern: regexp.MustCompile(`(^|[^\p{L}])([А-ЯЁ][а-яё]+(?:-[А-ЯЁ][а-яё]+)?\s+[А-ЯЁ][а-яё]+\s+[А-ЯЁ][а-яё]*(?:(?:ович|евич|ич)(?:а|у|ем|е)?|(?:овн|евн|ичн)(?:а|ы|е|у|ой|ою)))([^а-яёА-ЯЁ]|$)`), valueSlot: 2},
}

func MaskPII(text string) MaskResult {
	result := MaskResult{
		MaskedText:   text,
		Replacements: make(map[string]string),
		MaskedTypes:  make([]string, 0),
		TokenTypes:   make([]string, 0),
	}
	counts := make(map[string]int)
	seenTypes := make(map[string]bool)
	for _, item := range piiPatterns {
		cur := result.MaskedText
		var out strings.Builder
		out.Grow(len(cur))
		pos := 0
		for pos < len(cur) {
			indices := item.pattern.FindStringSubmatchIndex(cur[pos:])
			if indices == nil || len(indices) < (item.valueSlot+1)*2 {
				out.WriteString(cur[pos:])
				break
			}
			valStart := pos + indices[item.valueSlot*2]
			valEnd := pos + indices[item.valueSlot*2+1]
			if valStart < pos || valEnd <= valStart {
				out.WriteString(cur[pos:])
				break
			}
			value := cur[valStart:valEnd]
			counts[item.tokenType]++
			placeholder := "[" + item.tokenType + "_" + itoa(counts[item.tokenType]) + "]"
			result.Replacements[placeholder] = value
			result.MaskedCount++
			if !seenTypes[item.tokenType] {
				result.MaskedTypes = append(result.MaskedTypes, item.display)
				result.TokenTypes = append(result.TokenTypes, item.tokenType)
				seenTypes[item.tokenType] = true
			}
			out.WriteString(cur[pos:valStart])
			out.WriteString(placeholder)
			// Advance only to the end of valueSlot so the trailing separator
			// remains available as the leading boundary for an adjacent value.
			pos = valEnd
		}
		result.MaskedText = out.String()
	}
	return result
}

func UnmaskPII(text string, replacements map[string]string) string {
	for placeholder, value := range replacements {
		text = strings.ReplaceAll(text, placeholder, value)
	}
	return text
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buffer [20]byte
	i := len(buffer)
	for value > 0 {
		i--
		buffer[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buffer[i:])
}
