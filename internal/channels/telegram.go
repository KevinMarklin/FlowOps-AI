package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"flowops-ai/internal/intake"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type telegramUpdate struct {
	UpdateID int64           `json:"update_id"`
	Message  telegramMessage `json:"message"`
	Callback *struct {
		ID   string `json:"id"`
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Message telegramMessage `json:"message"`
		Data    string          `json:"data"`
	} `json:"callback_query"`
}
type telegramMessage struct {
	MessageID int64  `json:"message_id"`
	Text      string `json:"text"`
	From      struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
}

var telegramAPIBase = "https://api.telegram.org"

func telegramRequest(ctx context.Context, token, method string, values url.Values, body any) (*http.Response, error) {
	endpoint := strings.TrimRight(telegramAPIBase, "/") + "/bot" + token + "/" + method
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+query(values), reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return (&http.Client{Timeout: 40 * time.Second, CheckRedirect: rejectChannelRedirect}).Do(req)
}

func fetchTelegramBotInfo(ctx context.Context, token string) (int64, string, string, error) {
	resp, err := telegramRequest(ctx, token, "getMe", nil, nil)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	var payload struct {
		OK     bool `json:"ok"`
		Result struct {
			ID        int64  `json:"id"`
			Username  string `json:"username"`
			FirstName string `json:"first_name"`
		} `json:"result"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&payload); err != nil {
		return 0, "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !payload.OK {
		return 0, "", "", fmt.Errorf("Telegram getMe failed: HTTP %d", resp.StatusCode)
	}
	return payload.Result.ID, strings.TrimSpace(payload.Result.Username), strings.TrimSpace(payload.Result.FirstName), nil
}
func query(values url.Values) string {
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}
func sendTelegramMessage(ctx context.Context, token string, chatID int64, text string, ticketIDs ...int) error {
	id := 0
	if len(ticketIDs) > 0 {
		id = ticketIDs[0]
	}
	screen := employeeReplyScreen(id, text)
	if id > 0 {
		screen.Buttons = append(screen.Buttons, []telegramButton{{"Вопрос решён", fmt.Sprintf("emp:yes:%d", id)}, {"Не помогло", fmt.Sprintf("emp:no:%d", id)}})
		screen.Buttons = append(screen.Buttons, []telegramButton{{"✅ Прочитано", fmt.Sprintf("emp:read:%d", id)}})
	}
	return sendTelegramScreen(ctx, token, chatID, screen)
}
func telegramCommand(ctx context.Context, token, method string, body any) error {
	_, err := telegramCommandResult(ctx, token, method, body)
	return err
}

type telegramAPIError struct {
	code        int
	description string
}

func (e *telegramAPIError) Error() string {
	return fmt.Sprintf("Telegram operation failed: HTTP %d", e.code)
}
func telegramCommandResult(ctx context.Context, token, method string, body any) (int64, error) {
	resp, err := telegramRequest(ctx, token, method, nil, body)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return 0, fmt.Errorf("Telegram response is invalid")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !result.OK {
		return 0, &telegramAPIError{resp.StatusCode, result.Description}
	}
	var message telegramMessage
	_ = json.Unmarshal(result.Result, &message)
	return message.MessageID, nil
}
func telegramScreenBody(chatID int64, screen telegramScreen) map[string]any {
	body := map[string]any{"chat_id": chatID, "text": FormatTelegramMarkdown(screen.Text), "parse_mode": "HTML"}
	if screen.KeepHistory {
		body["keep_history"] = true
	}
	if len(screen.Buttons) > 0 {
		body["reply_markup"] = map[string]any{"inline_keyboard": screen.Buttons}
	}
	return body
}
func sendTelegramScreen(ctx context.Context, token string, chatID int64, screen telegramScreen) error {
	return telegramCommand(ctx, token, "sendMessage", telegramScreenBody(chatID, screen))
}
func runTelegram(ctx context.Context, tenantID, token string, builderConfig settings.Loader, statusUpdate func(string, string, string), ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}, services ...EmployeeTickets) {
	runTelegramWithMetadata(ctx, tenantID, token, builderConfig, statusUpdate, nil, ingest, logger, services...)
}

func runTelegramWithMetadata(ctx context.Context, tenantID, token string, builderConfig settings.Loader, statusUpdate func(string, string, string), metadataUpdate func(string, map[string]string), ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}, services ...EmployeeTickets) {
	ctx = security.WithTenantID(ctx, tenantID)
	var employeeTickets EmployeeTickets
	if len(services) > 0 {
		employeeTickets = services[0]
	}
	ui := newTelegramUI(token)
	drafts := newTelegramDrafts()
	if planner, ok := employeeTickets.(interface {
		BotIntakePlan(context.Context, string, string, intake.Details) intake.Plan
	}); ok {
		drafts.intake.planFn = func(chat int64, message string, details intake.Details) intake.Plan {
			return planner.BotIntakePlan(ctx, fmt.Sprintf("tg:%d", chat), message, details)
		}
	}
	if statusUpdate != nil {
		statusUpdate("telegram", "starting", "")
	}
	setupCtx, setupCancel := context.WithTimeout(ctx, 10*time.Second)
	if metadataUpdate != nil {
		if botID, username, firstName, infoErr := fetchTelegramBotInfo(setupCtx, token); infoErr == nil {
			meta := map[string]string{"status": "connected", "last_error": ""}
			if botID > 0 {
				meta["bot_id"] = strconv.FormatInt(botID, 10)
			}
			if username != "" {
				meta["bot_username"] = username
			}
			if firstName != "" {
				meta["bot_name"] = firstName
			}
			metadataUpdate("telegram", meta)
			if logger != nil && username != "" {
				logger.Info("Telegram bot identified", "tenant_id", tenantID, "bot_username", username)
			}
		} else if logger != nil {
			logger.Error("Telegram getMe failed", "error", "operation failed")
		}
	}
	if setupErr := configureTelegramMenu(setupCtx, token); setupErr != nil {
		logger.Error("Telegram menu setup failed", "error", "operation failed")
	}
	setupCancel()
	var offset int64
	client := &http.Client{Timeout: 40 * time.Second, CheckRedirect: rejectChannelRedirect}
	for ctx.Err() == nil {
		drafts.intake.purgeExpired()
		values := url.Values{"timeout": {"30"}, "allowed_updates": {`["message","callback_query"]`}}
		if offset > 0 {
			values.Set("offset", strconv.FormatInt(offset, 10))
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(telegramAPIBase, "/")+"/bot"+token+"/getUpdates?"+values.Encode(), nil)
		if err == nil {
			var resp *http.Response
			resp, err = client.Do(req)
			if err == nil {
				var payload struct {
					OK          bool             `json:"ok"`
					Result      []telegramUpdate `json:"result"`
					ErrorCode   int              `json:"error_code"`
					Description string           `json:"description"`
				}
				err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
				resp.Body.Close()
				if err == nil && !payload.OK {
					if payload.ErrorCode == http.StatusConflict {
						err = fmt.Errorf("Telegram 409 Conflict: %s", payload.Description)
					} else {
						err = fmt.Errorf("Telegram getUpdates returned ok=false: %s", payload.Description)
					}
				}
				if err != nil {
					if resp.StatusCode == http.StatusConflict {
						err = fmt.Errorf("Telegram 409 Conflict: another polling worker or webhook is active")
					}
					if strings.Contains(strings.ToLower(err.Error()), "conflict") {
						logger.Error("Telegram polling conflict", "tenant_id", tenantID, "channel", "telegram", "error", err.Error())
					}
				}
				if err == nil {
					if statusUpdate != nil {
						statusUpdate("telegram", "connected", "")
					}
					for _, update := range payload.Result {
						if update.UpdateID >= offset {
							offset = update.UpdateID + 1
						}
						var ticketID int
						loggedIngest := func(ctx context.Context, request models.IngestRequest) (IngestResult, error) {
							result, err := ingest(ctx, request)
							if err == nil {
								ticketID = result.TicketID
							}
							return result, err
						}
						err := handleTelegramEmployee(ctx, update, employeeTickets, builderConfig, loggedIngest, func(ctx context.Context, method string, body any) error {
							return ui.command(ctx, method, body)
						}, drafts)
						if ticketID > 0 {
							LogOutgoing(logger, "bot", fmt.Sprintf("tg:%d", update.Message.Chat.ID), ticketID, "AI", err)
						}
						if err != nil {
							logger.Error("Telegram employee action failed", "error", "operation failed")
						}
					}
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			logger.Error("Telegram polling failed", "error", "operation failed")
			if statusUpdate != nil {
				statusUpdate("telegram", "error", localizeTelegramPollingError(err))
			}
			waitContext(ctx, 3*time.Second)
		}
	}
}

func localizeTelegramPollingError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "409") || strings.Contains(msg, "conflict"):
		return "Конфликт получения обновлений: активен другой обработчик бота или установлен webhook"
	case strings.Contains(msg, "401") || strings.Contains(msg, "404") || strings.Contains(msg, "unauthorized"):
		return "Токен Telegram-бота отклонён сервером Telegram"
	case isTimeoutError(err):
		return "Превышено время ожидания ответа от сервера Telegram"
	default:
		return "Нет связи с сервером Telegram"
	}
}

func configureTelegramMenu(ctx context.Context, token string) error {
	commands := []map[string]string{{"command": "menu", "description": "Меню поддержки"}, {"command": "new", "description": "Новое обращение"}, {"command": "ticket", "description": "Открыть обращение по номеру"}, {"command": "help", "description": "Как работает поддержка"}}
	if err := telegramCommand(ctx, token, "setMyCommands", map[string]any{"commands": commands}); err != nil {
		return err
	}
	return telegramCommand(ctx, token, "setChatMenuButton", map[string]any{"menu_button": map[string]string{"type": "commands"}})
}
func waitContext(ctx context.Context, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
