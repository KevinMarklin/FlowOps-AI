package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type AIPolicy struct {
	DenyPersonalData      bool     `json:"deny_personal_data"`
	RequireConfirmation   *bool    `json:"require_confirmation,omitempty"`
	Mode                  string   `json:"mode"`
	Classification        *bool    `json:"classification,omitempty"`
	Routing               *bool    `json:"routing,omitempty"`
	Prioritization        *bool    `json:"prioritization,omitempty"`
	Answers               *bool    `json:"answers,omitempty"`
	DailyLimit            int      `json:"daily_limit"`
	ClarificationLimit    int      `json:"clarification_limit"`
	ClarificationLimitSet bool     `json:"-"`
	Sources               []string `json:"sources,omitempty"`
}

func (p *AIPolicy) UnmarshalJSON(data []byte) error {
	type alias struct {
		DenyPersonalData    bool     `json:"deny_personal_data"`
		RequireConfirmation *bool    `json:"require_confirmation,omitempty"`
		Mode                string   `json:"mode"`
		Classification      *bool    `json:"classification,omitempty"`
		Routing             *bool    `json:"routing,omitempty"`
		Prioritization      *bool    `json:"prioritization,omitempty"`
		Answers             *bool    `json:"answers,omitempty"`
		DailyLimit          int      `json:"daily_limit"`
		ClarificationLimit  *int     `json:"clarification_limit,omitempty"`
		Sources             []string `json:"sources,omitempty"`
	}
	var decoded alias
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("invalid AI policy JSON")
	}
	p.DenyPersonalData = decoded.DenyPersonalData
	p.RequireConfirmation = decoded.RequireConfirmation
	p.Mode = decoded.Mode
	p.Classification = decoded.Classification
	p.Routing = decoded.Routing
	p.Prioritization = decoded.Prioritization
	p.Answers = decoded.Answers
	p.DailyLimit = decoded.DailyLimit
	p.Sources = decoded.Sources
	if decoded.ClarificationLimit != nil {
		p.ClarificationLimit = *decoded.ClarificationLimit
		p.ClarificationLimitSet = true
	} else {
		p.ClarificationLimit = 0
		p.ClarificationLimitSet = false
	}
	return nil
}

func (p AIPolicy) MarshalJSON() ([]byte, error) {
	type encoded struct {
		DenyPersonalData    bool     `json:"deny_personal_data"`
		RequireConfirmation *bool    `json:"require_confirmation,omitempty"`
		Mode                string   `json:"mode"`
		Classification      *bool    `json:"classification,omitempty"`
		Routing             *bool    `json:"routing,omitempty"`
		Prioritization      *bool    `json:"prioritization,omitempty"`
		Answers             *bool    `json:"answers,omitempty"`
		DailyLimit          int      `json:"daily_limit"`
		ClarificationLimit  *int     `json:"clarification_limit,omitempty"`
		Sources             []string `json:"sources,omitempty"`
	}
	out := encoded{
		DenyPersonalData:    p.DenyPersonalData,
		RequireConfirmation: p.RequireConfirmation,
		Mode:                p.Mode,
		Classification:      p.Classification,
		Routing:             p.Routing,
		Prioritization:      p.Prioritization,
		Answers:             p.Answers,
		DailyLimit:          p.DailyLimit,
		Sources:             p.Sources,
	}
	if p.ClarificationLimitSet || p.ClarificationLimit != 0 {
		v := p.ClarificationLimit
		out.ClarificationLimit = &v
	}
	return json.Marshal(out)
}

func (p AIPolicy) Validate() error {
	if p.Mode == "automatic" && Disabled(p.RequireConfirmation) && len(p.Sources) == 0 {
		return errors.New("Автоматическое завершение требует списка разрешённых источников")
	}
	if p.Mode != "" && p.Mode != "manual" && p.Mode != "assistant" && p.Mode != "partial" && p.Mode != "automatic" {
		return errors.New("Неизвестный режим ИИ")
	}
	if p.DailyLimit < 0 || p.DailyLimit > 100000 || p.ClarificationLimit < 0 || p.ClarificationLimit > 20 || len(p.Sources) > 200 {
		return errors.New("Некорректные лимиты ИИ")
	}
	for _, source := range p.Sources {
		if strings.TrimSpace(source) == "" || len(source) > 200 {
			return errors.New("Некорректный источник ИИ")
		}
	}
	return nil
}
func Disabled(value *bool) bool { return value != nil && !*value }
